package mcpgateway

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/plazzag/polario-cli/internal/auth"
)

func TestGatewaySecurityChecksAndAllowlist(t *testing.T) {
	t.Parallel()
	allowed := newMockPolarioInstance(t, "allowed")
	blocked := newMockPolarioInstance(t, "blocked")

	_, gwSrv := startTestGateway(t, func(baseURL string) Options {
		return Options{
			PublicURL:        baseURL,
			AllowedInstances: []string{allowed.server.URL, "*.polario.de"},
			Stderr:           io.Discard,
		}
	})

	const redirectURI = "cursor://anysphere.cursor-retrieval/oauth/callback"
	clientID, _ := registerTestClient(t, gwSrv.URL, redirectURI, auth.TokenEndpointAuthNone)
	noRedirect := newNoRedirectClient()

	// 1. Unregistered redirect_uri must render HTML 400 and NEVER redirect.
	badRedirectURL := gwSrv.URL + "/authorize?response_type=code&client_id=" + url.QueryEscape(clientID) + "&redirect_uri=https://evil.example/cb&code_challenge=abc&code_challenge_method=S256"
	badResp, err := noRedirect.Get(badRedirectURL)
	if err != nil {
		t.Fatalf("GET bad redirect: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad redirect status = %d, want 400", badResp.StatusCode)
	}

	// 2. Disallowed instance URL on POST /authorize must re-render form with 400.
	verifier, _ := auth.GenerateCodeVerifier()
	txnID, cookies := startAuthorizeForm(t, gwSrv.URL, clientID, redirectURI, auth.CodeChallengeS256(verifier), "st-1")

	denyForm := url.Values{"txn": {txnID}, "instance_url": {blocked.server.URL}, "decision": {"allow"}}
	blockReq, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/authorize", strings.NewReader(denyForm.Encode()))
	blockReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		blockReq.AddCookie(c)
	}
	blockResp, err := noRedirect.Do(blockReq)
	if err != nil {
		t.Fatalf("POST blocked instance: %v", err)
	}
	blockBody, _ := io.ReadAll(blockResp.Body)
	_ = blockResp.Body.Close()
	if blockResp.StatusCode != http.StatusBadRequest || !strings.Contains(string(blockBody), "not permitted") {
		t.Fatalf("blocked instance status=%d body=%s", blockResp.StatusCode, blockBody)
	}

	// 3. Missing CSRF cookie on POST /authorize must return 403.
	noCSRFReq, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/authorize", strings.NewReader(denyForm.Encode()))
	noCSRFReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	noCSRFResp, err := noRedirect.Do(noCSRFReq)
	if err != nil {
		t.Fatalf("POST without CSRF: %v", err)
	}
	_ = noCSRFResp.Body.Close()
	if noCSRFResp.StatusCode != http.StatusForbidden {
		t.Fatalf("missing CSRF status = %d, want 403", noCSRFResp.StatusCode)
	}

	// 4. decision=deny redirects access_denied back to custom native app URI scheme.
	cancelForm := url.Values{"txn": {txnID}, "decision": {"deny"}}
	cancelReq, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/authorize", strings.NewReader(cancelForm.Encode()))
	cancelReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		cancelReq.AddCookie(c)
	}
	cancelResp, err := noRedirect.Do(cancelReq)
	if err != nil {
		t.Fatalf("POST deny: %v", err)
	}
	_ = cancelResp.Body.Close()
	if cancelResp.StatusCode != http.StatusFound || !strings.Contains(cancelResp.Header.Get("Location"), "error=access_denied") {
		t.Fatalf("deny status=%d location=%q", cancelResp.StatusCode, cancelResp.Header.Get("Location"))
	}

	// 5. Wildcard allowlist policy check.
	policy, err := ParseInstancePolicy([]string{"*.polario.de"})
	if err != nil {
		t.Fatalf("ParseInstancePolicy: %v", err)
	}
	if !policy.Allowed("https://staging.polario.de") {
		t.Error("expected https://staging.polario.de to be allowed")
	}
	if policy.Allowed("https://evilpolario.de") {
		t.Error("expected https://evilpolario.de to be rejected")
	}

	// 6. Healthz check.
	hz, err := http.Get(gwSrv.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	_ = hz.Body.Close()
	if hz.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200", hz.StatusCode)
	}
}

func TestGatewayPKCEMismatchRejected(t *testing.T) {
	t.Parallel()
	polario := newMockPolarioInstance(t, "pkce")
	_, gwSrv := startTestGateway(t, func(baseURL string) Options {
		return Options{PublicURL: baseURL, Stderr: io.Discard}
	})

	const clientRedirect = "https://librechat.example.com/callback"
	clientID, _ := registerTestClient(t, gwSrv.URL, clientRedirect, auth.TokenEndpointAuthNone)
	noRedirect := newNoRedirectClient()

	verifier, _ := auth.GenerateCodeVerifier()
	txnID, cookies := startAuthorizeForm(t, gwSrv.URL, clientID, clientRedirect, auth.CodeChallengeS256(verifier), "s-pkce")

	form := url.Values{"txn": {txnID}, "instance_url": {polario.server.URL}, "decision": {"allow"}}
	postReq, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/authorize", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		postReq.AddCookie(c)
	}
	postResp, err := noRedirect.Do(postReq)
	if err != nil {
		t.Fatalf("POST /authorize: %v", err)
	}
	_ = postResp.Body.Close()
	if postResp.StatusCode != http.StatusFound {
		t.Fatalf("POST /authorize status = %d, want 302", postResp.StatusCode)
	}

	idpResp, err := noRedirect.Get(postResp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("GET upstream authorize: %v", err)
	}
	_ = idpResp.Body.Close()
	if idpResp.StatusCode != http.StatusFound {
		t.Fatalf("upstream authorize status = %d, want 302", idpResp.StatusCode)
	}

	cbResp, err := noRedirect.Get(idpResp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("GET /oauth/callback: %v", err)
	}
	_ = cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusFound {
		t.Fatalf("GET /oauth/callback status = %d, want 302", cbResp.StatusCode)
	}
	clientCB, err := url.Parse(cbResp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse client callback: %v", err)
	}
	gwCode := clientCB.Query().Get("code")

	tokForm := url.Values{
		"grant_type":    {auth.GrantTypeAuthorizationCode},
		"client_id":     {clientID},
		"code":          {gwCode},
		"redirect_uri":  {clientRedirect},
		"code_verifier": {"wrong-verifier-value-that-does-not-match-challenge-123456"},
	}
	tokResp, err := noRedirect.PostForm(gwSrv.URL+"/token", tokForm)
	if err != nil {
		t.Fatalf("POST /token: %v", err)
	}
	body, _ := io.ReadAll(tokResp.Body)
	_ = tokResp.Body.Close()
	if tokResp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_grant") {
		t.Fatalf("PKCE mismatch status=%d body=%s", tokResp.StatusCode, body)
	}
}
