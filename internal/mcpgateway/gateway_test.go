package mcpgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/auth"
)

type staticBearerTransport struct {
	token string
	base  http.RoundTripper
}

func (s *staticBearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+s.token)
	base := s.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func connectTestMCPClient(t *testing.T, mcpEndpoint, bearerToken string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-host", Version: "1.0.0"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: mcpEndpoint,
		HTTPClient: &http.Client{
			Transport: &staticBearerTransport{token: bearerToken},
		},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}, nil)
	if err != nil {
		t.Fatalf("connect MCP client to %s: %v", mcpEndpoint, err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func startTestGateway(t *testing.T, optsFn func(baseURL string) Options) (*Gateway, *httptest.Server) {
	t.Helper()
	var handler http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	opts := optsFn(srv.URL)
	gw, err := New(opts)
	if err != nil {
		t.Fatalf("mcpgateway.New(): %v", err)
	}
	t.Cleanup(gw.Close)
	handler = gw.Handler()
	return gw, srv
}

func TestGatewayEndToEndOAuthAndMCPProxy(t *testing.T) {
	t.Parallel()
	polario := newMockPolarioInstance(t, "staging")

	_, gwSrv := startTestGateway(t, func(baseURL string) Options {
		return Options{
			PublicURL:       baseURL,
			DefaultInstance: polario.server.URL,
			Stderr:          io.Discard,
		}
	})

	// Unauthenticated /mcp must return 401 with RFC 9728 resource_metadata.
	unauthResp, err := http.Post(gwSrv.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST /mcp unauthenticated: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth /mcp status = %d, want 401", unauthResp.StatusCode)
	}
	if !strings.Contains(unauthResp.Header.Get("WWW-Authenticate"), "resource_metadata=") {
		t.Errorf("WWW-Authenticate missing resource_metadata: %q", unauthResp.Header.Get("WWW-Authenticate"))
	}

	// Verify RFC 9728 + RFC 8414 discovery metadata.
	prmResp, err := http.Get(gwSrv.URL + "/.well-known/oauth-protected-resource/mcp")
	if err != nil {
		t.Fatalf("GET PRM: %v", err)
	}
	defer func() { _ = prmResp.Body.Close() }()
	var prm map[string]any
	_ = json.NewDecoder(prmResp.Body).Decode(&prm)
	if prm["resource"] != gwSrv.URL+"/mcp" {
		t.Errorf("PRM resource = %v, want %s/mcp", prm["resource"], gwSrv.URL)
	}

	asResp, err := http.Get(gwSrv.URL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatalf("GET AS metadata: %v", err)
	}
	defer func() { _ = asResp.Body.Close() }()
	var asMeta map[string]any
	_ = json.NewDecoder(asResp.Body).Decode(&asMeta)
	if asMeta["authorization_endpoint"] != gwSrv.URL+"/authorize" {
		t.Errorf("AS authorization_endpoint = %v", asMeta["authorization_endpoint"])
	}

	// Complete full browser OAuth2 broker flow with confidential basic client.
	tokens := runBrowserOAuthFlow(t, gwSrv.URL, polario.server.URL, auth.TokenEndpointAuthBasic)

	// Connect real Streamable HTTP MCP client and invoke tools, resources, and prompts.
	session := connectTestMCPClient(t, gwSrv.URL+"/mcp", tokens.AccessToken)
	if !strings.Contains(session.InitializeResult().Instructions, polario.server.URL) {
		t.Errorf("Instructions missing instance URL: %q", session.InitializeResult().Instructions)
	}

	toolsRes, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(toolsRes.Tools) != 2 {
		t.Fatalf("len(Tools) = %d, want 2 (list_projects + polario_connection_info)", len(toolsRes.Tools))
	}

	callRes, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_projects"})
	if err != nil || callRes.IsError {
		t.Fatalf("CallTool(list_projects) err=%v isError=%v", err, callRes.IsError)
	}
	if tc, ok := callRes.Content[0].(*mcp.TextContent); !ok || !strings.Contains(tc.Text, "staging-proj-1") {
		t.Fatalf("unexpected list_projects result: %+v", callRes.Content)
	}

	infoRes, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: toolConnectionInfo})
	if err != nil || infoRes.IsError {
		t.Fatalf("CallTool(polario_connection_info) err=%v", err)
	}
	if tc, ok := infoRes.Content[0].(*mcp.TextContent); !ok || !strings.Contains(tc.Text, polario.server.URL) {
		t.Fatalf("unexpected connection info: %+v", infoRes.Content)
	}

	resRead, err := session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "polario://skills/event-bootstrap"})
	if err != nil || len(resRead.Contents) == 0 || !strings.Contains(resRead.Contents[0].Text, "Skill for staging") {
		t.Fatalf("ReadResource failed: err=%v res=%+v", err, resRead)
	}

	promptRes, err := session.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: "bootstrap_event"})
	if err != nil || len(promptRes.Messages) == 0 {
		t.Fatalf("GetPrompt failed: err=%v res=%+v", err, promptRes)
	}
}

func TestGatewayMultiUserIsolationAndDCRCaching(t *testing.T) {
	t.Parallel()
	alpha := newMockPolarioInstance(t, "alpha")
	beta := newMockPolarioInstance(t, "beta")

	_, gwSrv := startTestGateway(t, func(baseURL string) Options {
		return Options{PublicURL: baseURL, Stderr: io.Discard}
	})

	tokA1 := runBrowserOAuthFlow(t, gwSrv.URL, alpha.server.URL, auth.TokenEndpointAuthNone)
	tokB := runBrowserOAuthFlow(t, gwSrv.URL, beta.server.URL, auth.TokenEndpointAuthNone)
	tokA2 := runBrowserOAuthFlow(t, gwSrv.URL, alpha.server.URL, auth.TokenEndpointAuthPost)

	sessA1 := connectTestMCPClient(t, gwSrv.URL+"/mcp", tokA1.AccessToken)
	sessB := connectTestMCPClient(t, gwSrv.URL+"/mcp", tokB.AccessToken)
	sessA2 := connectTestMCPClient(t, gwSrv.URL+"/mcp", tokA2.AccessToken)

	checkInstance := func(sess *mcp.ClientSession, want string) {
		t.Helper()
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_projects"})
		if err != nil || res.IsError {
			t.Fatalf("CallTool(list_projects) err=%v isError=%v", err, res.IsError)
		}
		tc, ok := res.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatalf("unexpected content type %T", res.Content[0])
		}
		if !strings.Contains(tc.Text, want+"-proj-1") {
			t.Fatalf("got %s, want %s-proj-1", tc.Text, want)
		}
	}

	checkInstance(sessA1, "alpha")
	checkInstance(sessB, "beta")
	checkInstance(sessA2, "alpha")

	if got := alpha.dcrCount(); got != 1 {
		t.Errorf("alpha DCR call count = %d, want 1", got)
	}
	if got := beta.dcrCount(); got != 1 {
		t.Errorf("beta DCR call count = %d, want 1", got)
	}
}

func TestGatewayRefreshRevokeAndRestartPersistence(t *testing.T) {
	t.Parallel()
	polario := newMockPolarioInstance(t, "persist")
	statePath := filepath.Join(t.TempDir(), "gateway-state.json")

	store1, err := OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore(1): %v", err)
	}
	gw1, gwSrv := startTestGateway(t, func(baseURL string) Options {
		return Options{PublicURL: baseURL, Store: store1, Stderr: io.Discard}
	})

	tok := runBrowserOAuthFlow(t, gwSrv.URL, polario.server.URL, auth.TokenEndpointAuthNone)

	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("Stat(%s): %v", statePath, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("state file permissions = %o, want 0600", perm)
	}

	// Simulate restart with a fresh Store and Gateway on the same state file.
	gw1.Close()
	store2, err := OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore(2): %v", err)
	}
	gw2, err := New(Options{PublicURL: gwSrv.URL, Store: store2, Stderr: io.Discard})
	if err != nil {
		t.Fatalf("New(gw2): %v", err)
	}
	defer gw2.Close()

	form := url.Values{
		"grant_type":    {auth.GrantTypeRefreshToken},
		"client_id":     {tok.ClientID},
		"refresh_token": {tok.RefreshToken},
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	gw2.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /token refresh status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var refreshed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &refreshed)
	if refreshed.AccessToken == "" || refreshed.AccessToken == tok.AccessToken {
		t.Fatalf("expected rotated access token")
	}

	// Replaying old refresh token fails with 400 invalid_grant.
	replayRec := httptest.NewRecorder()
	replayReq := httptest.NewRequest(http.MethodPost, "/token", strings.NewReader(form.Encode()))
	replayReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	gw2.Handler().ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusBadRequest {
		t.Fatalf("replayed refresh status = %d, want 400", replayRec.Code)
	}

	// Revoke token and confirm /mcp returns 401 immediately.
	revForm := url.Values{"token": {refreshed.AccessToken}}
	revRec := httptest.NewRecorder()
	revReq := httptest.NewRequest(http.MethodPost, "/revoke", strings.NewReader(revForm.Encode()))
	revReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	gw2.Handler().ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusOK {
		t.Fatalf("POST /revoke status = %d, want 200", revRec.Code)
	}

	mcpRec := httptest.NewRecorder()
	mcpReq := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader([]byte(`{}`)))
	mcpReq.Header.Set("Authorization", "Bearer "+refreshed.AccessToken)
	gw2.Handler().ServeHTTP(mcpRec, mcpReq)
	if mcpRec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked /mcp status = %d, want 401", mcpRec.Code)
	}
}
