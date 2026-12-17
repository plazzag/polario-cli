package mcpgateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/plazzag/polario-cli/internal/auth"
)

var txnInputRegex = regexp.MustCompile(`name="txn" value="([^"]+)"`)

type testTokenPair struct {
	ClientID     string
	ClientSecret string
	AccessToken  string
	RefreshToken string
}

func newNoRedirectClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func registerTestClient(t *testing.T, gwURL, redirectURI, authMethod string) (string, string) {
	t.Helper()
	if authMethod == "" {
		authMethod = auth.TokenEndpointAuthNone
	}
	dcrBody, _ := json.Marshal(map[string]any{
		"client_name":                "LibreChat Test",
		"redirect_uris":              []string{redirectURI},
		"token_endpoint_auth_method": authMethod,
	})
	resp, err := newNoRedirectClient().Post(gwURL+"/register", "application/json", bytes.NewReader(dcrBody))
	if err != nil {
		t.Fatalf("POST /register: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /register status = %d, body = %s", resp.StatusCode, raw)
	}
	var regResp struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&regResp); err != nil {
		t.Fatalf("decode /register: %v", err)
	}
	return regResp.ClientID, regResp.ClientSecret
}

func startAuthorizeForm(t *testing.T, gwURL, clientID, redirectURI, challenge, state string) (string, []*http.Cookie) {
	t.Helper()
	authReqURL := fmt.Sprintf("%s/authorize?response_type=code&client_id=%s&redirect_uri=%s&code_challenge=%s&code_challenge_method=S256&state=%s&scope=%s&resource=%s",
		gwURL,
		url.QueryEscape(clientID),
		url.QueryEscape(redirectURI),
		url.QueryEscape(challenge),
		url.QueryEscape(state),
		url.QueryEscape(auth.ScopeMCPTools),
		url.QueryEscape(gwURL+"/mcp"),
	)
	resp, err := newNoRedirectClient().Get(authReqURL)
	if err != nil {
		t.Fatalf("GET /authorize: %v", err)
	}
	htmlBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /authorize status = %d, body = %s", resp.StatusCode, htmlBytes)
	}
	match := txnInputRegex.FindSubmatch(htmlBytes)
	if len(match) < 2 {
		t.Fatalf("GET /authorize HTML missing txn input")
	}
	return string(match[1]), resp.Cookies()
}

func runBrowserOAuthFlow(t *testing.T, gwURL, instanceURL, authMethod string) testTokenPair {
	t.Helper()
	if authMethod == "" {
		authMethod = auth.TokenEndpointAuthNone
	}
	noRedirect := newNoRedirectClient()
	const clientRedirect = "https://librechat.example.com/api/mcp/polario/oauth/callback"

	clientID, clientSecret := registerTestClient(t, gwURL, clientRedirect, authMethod)

	verifier, _ := auth.GenerateCodeVerifier()
	challenge := auth.CodeChallengeS256(verifier)
	state := "librechat-state-123"
	txnID, cookies := startAuthorizeForm(t, gwURL, clientID, clientRedirect, challenge, state)

	form := url.Values{
		"txn":          {txnID},
		"instance_url": {instanceURL},
		"decision":     {"allow"},
	}
	postReq, _ := http.NewRequest(http.MethodPost, gwURL+"/authorize", strings.NewReader(form.Encode()))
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
		t.Fatalf("parse downstream redirect: %v", err)
	}
	if clientCB.Query().Get("state") != state || clientCB.Query().Get("iss") != gwURL {
		t.Fatalf("unexpected downstream callback query: %s", clientCB.RawQuery)
	}

	tokForm := url.Values{
		"grant_type":    {auth.GrantTypeAuthorizationCode},
		"code":          {clientCB.Query().Get("code")},
		"redirect_uri":  {clientRedirect},
		"code_verifier": {verifier},
		"resource":      {gwURL + "/mcp"},
	}
	if authMethod != auth.TokenEndpointAuthBasic {
		tokForm.Set("client_id", clientID)
	}
	if authMethod == auth.TokenEndpointAuthPost {
		tokForm.Set("client_secret", clientSecret)
	}
	tokReq, _ := http.NewRequest(http.MethodPost, gwURL+"/token", strings.NewReader(tokForm.Encode()))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if authMethod == auth.TokenEndpointAuthBasic {
		tokReq.SetBasicAuth(clientID, clientSecret)
	}
	tokResp, err := noRedirect.Do(tokReq)
	if err != nil {
		t.Fatalf("POST /token: %v", err)
	}
	defer func() { _ = tokResp.Body.Close() }()
	if tokResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(tokResp.Body)
		t.Fatalf("POST /token status = %d, body = %s", tokResp.StatusCode, raw)
	}
	var tokJSON struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(tokResp.Body).Decode(&tokJSON); err != nil {
		t.Fatalf("decode /token: %v", err)
	}
	return testTokenPair{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		AccessToken:  tokJSON.AccessToken,
		RefreshToken: tokJSON.RefreshToken,
	}
}
