package mcpgateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/plazzag/polario-cli/internal/auth"
)

func TestGatewayOAuthConformanceAndNegativeAuth(t *testing.T) {
	t.Parallel()
	polario := newMockPolarioInstance(t, "oauth")
	_, gwSrv := startTestGateway(t, func(baseURL string) Options {
		return Options{PublicURL: baseURL, Stderr: io.Discard}
	})
	noRedirect := newNoRedirectClient()

	// 1. Metadata includes revocation_endpoint_auth_methods_supported.
	metaResp, err := http.Get(gwSrv.URL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatalf("GET AS metadata: %v", err)
	}
	var meta map[string]any
	_ = json.NewDecoder(metaResp.Body).Decode(&meta)
	_ = metaResp.Body.Close()
	if meta["revocation_endpoint_auth_methods_supported"] == nil {
		t.Errorf("expected revocation_endpoint_auth_methods_supported in AS metadata")
	}

	// 2. RFC 8252 §7.3 loopback redirect URI matching (any port on 127.0.0.1).
	loopClientID, _ := registerTestClient(t, gwSrv.URL, "http://127.0.0.1:41000/cb", auth.TokenEndpointAuthNone)
	verifier, _ := auth.GenerateCodeVerifier()
	txnID, _ := startAuthorizeForm(t, gwSrv.URL, loopClientID, "http://127.0.0.1:59999/cb", auth.CodeChallengeS256(verifier), "loop-st")
	if txnID == "" {
		t.Fatal("expected RFC 8252 loopback redirect URI on different port to succeed")
	}

	// 3. Confidential client negative auth tests (basic + post).
	basicID, basicSecret := registerTestClient(t, gwSrv.URL, "https://app.example.com/cb", auth.TokenEndpointAuthBasic)
	postID, postSecret := registerTestClient(t, gwSrv.URL, "https://app.example.com/cb", auth.TokenEndpointAuthPost)

	sendTokenReq := func(form url.Values, useBasic bool, bID, bSec string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if useBasic {
			req.SetBasicAuth(bID, bSec)
		}
		resp, reqErr := noRedirect.Do(req)
		if reqErr != nil {
			t.Fatalf("POST /token: %v", reqErr)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(raw)
	}

	if st, body := sendTokenReq(url.Values{"grant_type": {auth.GrantTypeRefreshToken}, "refresh_token": {"x"}}, true, basicID, "wrong"); st != http.StatusUnauthorized || !strings.Contains(body, "invalid_client") {
		t.Errorf("wrong basic secret: status=%d body=%s", st, body)
	}
	if st, body := sendTokenReq(url.Values{"grant_type": {auth.GrantTypeRefreshToken}, "client_id": {basicID}, "client_secret": {basicSecret}}, false, "", ""); st != http.StatusUnauthorized {
		t.Errorf("basic client with post secret: status=%d body=%s", st, body)
	}
	if st, body := sendTokenReq(url.Values{"grant_type": {auth.GrantTypeRefreshToken}}, true, postID, postSecret); st != http.StatusUnauthorized {
		t.Errorf("post client with basic auth: status=%d body=%s", st, body)
	}
	if st, body := sendTokenReq(url.Values{}, true, basicID, basicSecret); st != http.StatusBadRequest || !strings.Contains(body, "invalid_request") {
		t.Errorf("missing grant_type: status=%d body=%s", st, body)
	}
	if st, body := sendTokenReq(url.Values{"grant_type": {"client_credentials"}}, true, basicID, basicSecret); st != http.StatusBadRequest || !strings.Contains(body, "unsupported_grant_type") {
		t.Errorf("unknown grant_type: status=%d body=%s", st, body)
	}

	// 4. Cross-client refresh theft rejected; public client empty client_secret= accepted.
	tokA := runBrowserOAuthFlow(t, gwSrv.URL, polario.server.URL, auth.TokenEndpointAuthNone)
	tokB := runBrowserOAuthFlow(t, gwSrv.URL, polario.server.URL, auth.TokenEndpointAuthNone)

	if st, body := sendTokenReq(url.Values{
		"grant_type":    {auth.GrantTypeRefreshToken},
		"client_id":     {tokB.ClientID},
		"refresh_token": {tokA.RefreshToken},
	}, false, "", ""); st != http.StatusBadRequest || !strings.Contains(body, "invalid_grant") {
		t.Errorf("cross-client refresh theft: status=%d body=%s", st, body)
	}
	if st, body := sendTokenReq(url.Values{
		"grant_type":    {auth.GrantTypeRefreshToken},
		"client_id":     {tokB.ClientID},
		"client_secret": {""},
		"refresh_token": {tokB.RefreshToken},
	}, false, "", ""); st != http.StatusOK {
		t.Errorf("public client empty client_secret=: status=%d body=%s", st, body)
	}

	// 5. Concurrent refresh CAS race: exactly 1 of 6 succeeds.
	var (
		wg       sync.WaitGroup
		okCount  atomic.Int32
		errCount atomic.Int32
	)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, _ := sendTokenReq(url.Values{
				"grant_type":    {auth.GrantTypeRefreshToken},
				"client_id":     {tokA.ClientID},
				"refresh_token": {tokA.RefreshToken},
			}, false, "", "")
			switch st {
			case http.StatusOK:
				okCount.Add(1)
			case http.StatusBadRequest:
				errCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if okCount.Load() != 1 || errCount.Load() != 5 {
		t.Errorf("concurrent refresh CAS: ok=%d err=%d, want 1 and 5", okCount.Load(), errCount.Load())
	}
}

func TestGatewayCallbackNegativePathsAndDCREviction(t *testing.T) {
	t.Parallel()
	polario := newMockPolarioInstance(t, "cb")
	_, gwSrv := startTestGateway(t, func(baseURL string) Options {
		return Options{PublicURL: baseURL, Stderr: io.Discard}
	})
	noRedirect := newNoRedirectClient()

	resp, err := noRedirect.Get(gwSrv.URL + "/oauth/callback")
	if err != nil {
		t.Fatalf("GET callback missing state: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("missing state status = %d, want 400", resp.StatusCode)
	}

	resp2, err := noRedirect.Get(gwSrv.URL + "/oauth/callback?state=does-not-exist&code=abc")
	if err != nil {
		t.Fatalf("GET callback unknown state: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown state status = %d, want 400", resp2.StatusCode)
	}

	// Upstream invalid_client on code exchange evicts cached upstream DCR client.
	const clientRedirect = "https://librechat.example.com/cb"
	cid, _ := registerTestClient(t, gwSrv.URL, clientRedirect, auth.TokenEndpointAuthNone)
	verifier, _ := auth.GenerateCodeVerifier()
	txnID, cookies := startAuthorizeForm(t, gwSrv.URL, cid, clientRedirect, auth.CodeChallengeS256(verifier), "st-dcr")

	polario.setFailNextCodeInvalidClient(true)

	postReq, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/authorize", strings.NewReader(url.Values{
		"txn":          {txnID},
		"instance_url": {polario.server.URL},
		"decision":     {"allow"},
	}.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		postReq.AddCookie(c)
	}
	postResp, err := noRedirect.Do(postReq)
	if err != nil {
		t.Fatalf("POST /authorize: %v", err)
	}
	_ = postResp.Body.Close()

	idpResp, err := noRedirect.Get(postResp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("GET upstream authorize: %v", err)
	}
	_ = idpResp.Body.Close()

	cbResp, err := noRedirect.Get(idpResp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("GET callback: %v", err)
	}
	_ = cbResp.Body.Close()
	if !strings.Contains(cbResp.Header.Get("Location"), "error=server_error") {
		t.Fatalf("expected server_error redirect, got %q", cbResp.Header.Get("Location"))
	}

	_ = runBrowserOAuthFlow(t, gwSrv.URL, polario.server.URL, auth.TokenEndpointAuthNone)
	if got := polario.dcrCount(); got != 2 {
		t.Errorf("dcrCount after invalid_client eviction = %d, want 2", got)
	}
}

func TestNormalizePublicURLAndRedirectURIValidation(t *testing.T) {
	t.Parallel()

	validPublic := map[string]string{
		"https://polario-mcp.example.com":      "https://polario-mcp.example.com",
		"https://polario-mcp.example.com/mcp":  "https://polario-mcp.example.com",
		"https://POLARIO-MCP.example.com/MCP/": "https://polario-mcp.example.com",
		"http://127.0.0.1:8080":                "http://127.0.0.1:8080",
		"http://localhost:8080/mcp":            "http://localhost:8080",
	}
	for in, want := range validPublic {
		got, _, _, err := normalizePublicURL(in)
		if err != nil {
			t.Errorf("normalizePublicURL(%q) unexpected error: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("normalizePublicURL(%q) = %q, want %q", in, got, want)
		}
	}

	invalidPublic := []string{
		"",
		"http://polario-mcp.example.com",
		"https://polario-mcp.example.com/subpath",
		"https://polario-mcp.example.com/subpath/mcp",
		"ftp://polario-mcp.example.com",
		"https://user:pass@polario-mcp.example.com",
		"https://polario-mcp.example.com?foo=bar",
	}
	for _, in := range invalidPublic {
		if _, _, _, err := normalizePublicURL(in); err == nil {
			t.Errorf("normalizePublicURL(%q) expected error, got nil", in)
		}
	}

	redirectCases := []struct {
		uri  string
		want bool
	}{
		{"https://librechat.example.com/api/mcp/callback", true},
		{"http://127.0.0.1:8080/callback", true},
		{"http://localhost:3000/cb", true},
		{"cursor://anysphere.cursor-retrieval/oauth/callback", true},
		{"http://evil.example.com/cb", false},
		{"javascript:alert(1)", false},
		{"data:text/html,hi", false},
		{"file:///etc/passwd", false},
		{"https://app.example.com/cb#frag", false},
		{"https://user@app.example.com/cb", false},
	}
	for _, tc := range redirectCases {
		if got := isValidDownstreamRedirectURI(tc.uri); got != tc.want {
			t.Errorf("isValidDownstreamRedirectURI(%q) = %v, want %v", tc.uri, got, tc.want)
		}
	}

	// /token must reject missing redirect_uri on authorization_code grant (OAuth 2.1 §4.1.3).
	gw, err := New(Options{PublicURL: "http://127.0.0.1:8080", Stderr: io.Discard})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_ = gw.store.SaveClient(DownstreamClient{
		ClientID:                "c1",
		RedirectURIs:            []string{"https://app.example.com/cb"},
		GrantTypes:              []string{auth.GrantTypeAuthorizationCode},
		TokenEndpointAuthMethod: auth.TokenEndpointAuthNone,
	})
	v, _ := auth.GenerateCodeVerifier()
	gw.authCodes["code-1"] = pendingAuthCode{
		Code:                "code-1",
		DownstreamClientID:  "c1",
		DownstreamRedirect:  "https://app.example.com/cb",
		DownstreamChallenge: auth.CodeChallengeS256(v),
		ExpiresAt:           time.Now().Add(time.Minute),
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/token", strings.NewReader(url.Values{
		"grant_type":    {auth.GrantTypeAuthorizationCode},
		"client_id":     {"c1"},
		"code":          {"code-1"},
		"code_verifier": {v},
	}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	gw.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_grant") {
		t.Errorf("missing redirect_uri on /token: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestGatewayRevokeRequiresConfidentialAuthAndOwnership(t *testing.T) {
	t.Parallel()
	polario := newMockPolarioInstance(t, "revoke-auth")
	gw, gwSrv := startTestGateway(t, func(baseURL string) Options {
		return Options{PublicURL: baseURL, Stderr: io.Discard}
	})

	basicTok := runBrowserOAuthFlow(t, gwSrv.URL, polario.server.URL, auth.TokenEndpointAuthBasic)
	otherClientID, _ := registerTestClient(t, gwSrv.URL, "https://other.example.com/cb", auth.TokenEndpointAuthNone)

	// 1. Unauthenticated /revoke for a confidential client's token must return 401 and NOT revoke it.
	unauthReq, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/revoke", strings.NewReader(url.Values{"token": {basicTok.AccessToken}}.Encode()))
	unauthReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	unauthResp, err := http.DefaultClient.Do(unauthReq)
	if err != nil {
		t.Fatalf("unauthenticated POST /revoke: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /revoke for confidential client status = %d, want 401", unauthResp.StatusCode)
	}
	if _, ok := gw.store.FindGrantByAccessToken(basicTok.AccessToken); !ok {
		t.Fatal("confidential client grant was revoked without client authentication")
	}

	// 2. Different authenticated client attempting to revoke another client's token must NOT revoke it (RFC 7009 §2.1/§2.2).
	crossForm := url.Values{"client_id": {otherClientID}, "token": {basicTok.AccessToken}}
	crossReq, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/revoke", strings.NewReader(crossForm.Encode()))
	crossReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	crossResp, err := http.DefaultClient.Do(crossReq)
	if err != nil {
		t.Fatalf("cross-client POST /revoke: %v", err)
	}
	_ = crossResp.Body.Close()
	if crossResp.StatusCode != http.StatusOK {
		t.Fatalf("cross-client /revoke status = %d, want 200", crossResp.StatusCode)
	}
	if _, ok := gw.store.FindGrantByAccessToken(basicTok.AccessToken); !ok {
		t.Fatal("grant was revoked by a different client that does not own the token")
	}

	// 3. Owning confidential client authenticating with valid Basic credentials revokes the grant.
	ownerReq, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/revoke", strings.NewReader(url.Values{"token": {basicTok.AccessToken}}.Encode()))
	ownerReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ownerReq.SetBasicAuth(basicTok.ClientID, basicTok.ClientSecret)
	ownerResp, err := http.DefaultClient.Do(ownerReq)
	if err != nil {
		t.Fatalf("owner POST /revoke: %v", err)
	}
	_ = ownerResp.Body.Close()
	if ownerResp.StatusCode != http.StatusOK {
		t.Fatalf("owner /revoke status = %d, want 200", ownerResp.StatusCode)
	}
	if _, ok := gw.store.FindGrantByAccessToken(basicTok.AccessToken); ok {
		t.Fatal("expected owning confidential client /revoke to delete grant")
	}
}
