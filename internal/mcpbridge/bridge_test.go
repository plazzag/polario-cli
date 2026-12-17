package mcpbridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
)

type mockPolarioInstance struct {
	server *httptest.Server
	name   string

	mu                  sync.Mutex
	expectedChallenge   string
	registeredRedirect  string
	registeredClientID  string
	expectedCode        string
	expectedAccessToken string
	onMCPRequest        func(w http.ResponseWriter, r *http.Request) bool
}

func newMockPolarioInstance(t *testing.T, name string) *mockPolarioInstance {
	t.Helper()
	m := &mockPolarioInstance{
		name:                name,
		registeredClientID:  "client-" + name,
		expectedCode:        "code-" + name,
		expectedAccessToken: "access-" + name,
	}

	upstreamMCP := mcp.NewServer(
		&mcp.Implementation{Name: "polario-mcp-" + name, Version: "2.0.0"},
		&mcp.ServerOptions{Instructions: "Polario instructions for " + name},
	)

	upstreamMCP.AddTool(&mcp.Tool{
		Name:        "list_projects",
		Description: "List Polario projects for " + name,
		InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{
			StructuredContent: map[string]any{
				"instance": name,
				"projects": []string{"proj-1"},
			},
		}, nil
	})

	upstreamMCP.AddResource(&mcp.Resource{
		URI:         "polario://skills/event-bootstrap",
		Name:        "event-bootstrap",
		Title:       "Event Bootstrap",
		Description: "Workflow guide for " + name,
		MIMEType:    "text/markdown",
	}, func(_ context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{
					URI:      "polario://skills/event-bootstrap",
					MIMEType: "text/markdown",
					Text:     "# Bootstrap for " + name,
				},
			},
		}, nil
	})

	upstreamMCP.AddPrompt(&mcp.Prompt{
		Name:        "setup_event",
		Description: "Setup event prompt for " + name,
	}, func(_ context.Context, _ *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{
			Description: "Prompt for " + name,
			Messages: []*mcp.PromptMessage{
				{
					Role:    "user",
					Content: &mcp.TextContent{Text: "Configure " + name},
				},
			},
		}, nil
	})

	mcpHandler := mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server {
		return upstreamMCP
	}, &mcp.StreamableHTTPOptions{Stateless: true})

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource/api/mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource":              m.server.URL + "/api/mcp",
			"authorization_servers": []string{m.server.URL + "/auth/connect"},
			"scopes_supported":      []string{auth.ScopeMCPTools},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server/auth/connect", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                           m.server.URL + "/auth/connect",
			"authorization_endpoint":           m.server.URL + "/auth/connect/authorize",
			"token_endpoint":                   m.server.URL + "/auth/connect/token",
			"registration_endpoint":            m.server.URL + "/auth/connect/register",
			"code_challenge_methods_supported": []string{auth.CodeChallengeMethodS256},
			"scopes_supported":                 []string{auth.ScopeMCPTools},
		})
	})
	mux.HandleFunc("/auth/connect/register", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			RedirectURIs []string `json:"redirect_uris"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		m.mu.Lock()
		if len(body.RedirectURIs) > 0 {
			m.registeredRedirect = body.RedirectURIs[0]
		}
		clientID := m.registeredClientID
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": clientID})
	})
	mux.HandleFunc("/auth/connect/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		m.mu.Lock()
		defer m.mu.Unlock()
		if r.Form.Get("code") != m.expectedCode || r.Form.Get("redirect_uri") != m.registeredRedirect {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant"})
			return
		}
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != m.expectedChallenge {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  m.expectedAccessToken,
			"expires_in":    900,
			"refresh_token": "refresh-" + name,
			"scope":         auth.ScopeMCPTools,
			"token_type":    "Bearer",
		})
	})
	mux.Handle("/api/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		wantAuth := "Bearer " + m.expectedAccessToken
		hook := m.onMCPRequest
		m.mu.Unlock()
		if r.Header.Get("Authorization") != wantAuth {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if hook != nil && hook(w, r) {
			return
		}
		mcpHandler.ServeHTTP(w, r)
	}))

	m.server = httptest.NewServer(mux)
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockPolarioInstance) setChallengeFromAuthURL(t *testing.T, rawAuthURL string) (redirectURI, state string) {
	t.Helper()
	u, err := url.Parse(rawAuthURL)
	if err != nil {
		t.Fatalf("parse auth URL: %v", err)
	}
	q := u.Query()
	m.mu.Lock()
	m.expectedChallenge = q.Get("code_challenge")
	m.mu.Unlock()
	return q.Get("redirect_uri"), q.Get("state")
}

func connectTestBridge(t *testing.T, b *Bridge) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	serverTransport, clientTransport := mcp.NewInMemoryTransports()

	errCh := make(chan error, 1)
	go func() {
		errCh <- b.Run(ctx, serverTransport)
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-chat-host", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		cancel()
		t.Fatalf("connect test MCP client: %v", err)
	}

	t.Cleanup(func() {
		_ = session.Close()
		cancel()
		if runErr := <-errCh; runErr != nil && !errors.Is(runErr, context.Canceled) {
			t.Errorf("bridge.Run returned unexpected error: %v", runErr)
		}
	})
	return session
}

func decodeToolJSON(t *testing.T, res *mcp.CallToolResult) map[string]any {
	t.Helper()
	if res == nil || len(res.Content) == 0 {
		t.Fatalf("expected non-empty tool content, got %+v", res)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", res.Content[0])
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
		t.Fatalf("decode tool JSON %q: %v", tc.Text, err)
	}
	return out
}

func TestBridgeInChatEnvironmentAndAutomaticOAuth(t *testing.T) {
	ctx := context.Background()
	envA := newMockPolarioInstance(t, "staging")

	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))
	var stderr bytes.Buffer

	bridge := New(Options{
		Store:          store,
		RequestTimeout: 10 * time.Second,
		LoginTimeout:   30 * time.Second,
		NoBrowser:      true,
		Stderr:         &stderr,
	})
	bridge.TryAutoConnect(ctx, "")

	session := connectTestBridge(t, bridge)

	// 1. Starts cleanly without login; status reports no environment yet.
	statusRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: toolStatus})
	if err != nil {
		t.Fatalf("polario_status: %v", err)
	}
	status := decodeToolJSON(t, statusRes)
	if status["connected"] != false || status["environment"] != "" {
		t.Fatalf("unexpected initial status: %v", status)
	}

	// 2. Starting OAuth2 before defining an environment is rejected cleanly.
	oauthEarly, err := session.CallTool(ctx, &mcp.CallToolParams{Name: toolOAuthStart})
	if err != nil {
		t.Fatalf("polario_oauth_start early: %v", err)
	}
	if !oauthEarly.IsError {
		t.Fatalf("expected IsError when starting OAuth2 without environment, got %+v", oauthEarly)
	}

	// 3. Define Polario environment in chat (normalizes /cms/ suffix).
	setRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: toolSetEnvironment,
		Arguments: map[string]any{
			"instanceUrl": envA.server.URL + "/cms/",
			"profile":     "staging",
		},
	})
	if err != nil || setRes.IsError {
		t.Fatalf("polario_set_environment failed: res=%+v err=%v", setRes, err)
	}
	setData := decodeToolJSON(t, setRes)
	if setData["status"] != "auth_required" || setData["environment"] != envA.server.URL {
		t.Fatalf("unexpected set_environment response: %v", setData)
	}

	// 4. Start OAuth 2.1 + PKCE login and hit loopback callback.
	startRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: toolOAuthStart})
	if err != nil || startRes.IsError {
		t.Fatalf("polario_oauth_start failed: res=%+v err=%v", startRes, err)
	}
	startData := decodeToolJSON(t, startRes)
	redirectURI, state := envA.setChallengeFromAuthURL(t, startData["authorizationUrl"].(string))

	cbURL, _ := url.Parse(redirectURI)
	cbQ := cbURL.Query()
	cbQ.Set("code", envA.expectedCode)
	cbQ.Set("state", state)
	cbQ.Set("iss", envA.server.URL+"/auth/connect")
	cbURL.RawQuery = cbQ.Encode()

	resp, err := http.Get(cbURL.String())
	if err != nil {
		t.Fatalf("GET local callback: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("callback HTTP status = %d, want 200", resp.StatusCode)
	}

	// 5. Confirm OAuth completion and test native + proxy tools + skills.
	compRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      toolOAuthComplete,
		Arguments: map[string]any{"waitSeconds": 5},
	})
	if err != nil || compRes.IsError {
		t.Fatalf("polario_oauth_complete failed: res=%+v err=%v", compRes, err)
	}
	compData := decodeToolJSON(t, compRes)
	if compData["status"] != "connected" || compData["environment"] != envA.server.URL {
		t.Fatalf("unexpected oauth_complete response: %v", compData)
	}

	nativeCall, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_projects"})
	if err != nil || nativeCall.IsError {
		t.Fatalf("native list_projects failed: res=%+v err=%v", nativeCall, err)
	}
	if sc, ok := nativeCall.StructuredContent.(map[string]any); !ok || sc["instance"] != "staging" {
		t.Fatalf("native list_projects StructuredContent = %#v, want instance=staging", nativeCall.StructuredContent)
	}

	proxyCall, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      toolMCPCall,
		Arguments: map[string]any{"name": "list_projects", "arguments": map[string]any{}},
	})
	if err != nil || proxyCall.IsError {
		t.Fatalf("polario_mcp_call failed: res=%+v err=%v", proxyCall, err)
	}

	skillRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      toolMCPSkills,
		Arguments: map[string]any{"name": "event-bootstrap"},
	})
	if err != nil || skillRes.IsError {
		t.Fatalf("polario_mcp_skills failed: res=%+v err=%v", skillRes, err)
	}
	if !strings.Contains(decodeToolJSON(t, skillRes)["content"].(string), "Bootstrap for staging") {
		t.Fatalf("unexpected skill content: %+v", skillRes)
	}
}

func TestBridgeManualCallbackSwitchAndLogout(t *testing.T) {
	ctx := context.Background()
	envA := newMockPolarioInstance(t, "staging")
	envB := newMockPolarioInstance(t, "prod")

	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))
	// Pre-seed envA credentials so switching to envA reuses them, then switch to envB via manual callbackUrl paste.
	if err := store.UpsertProfile(config.Profile{
		Name:        "staging",
		InstanceURL: envA.server.URL,
		Resource:    envA.server.URL + "/api/mcp",
		AccessToken: envA.expectedAccessToken,
		ExpiresAt:   time.Now().Add(1 * time.Hour).Unix(),
		Scope:       auth.ScopeMCPTools,
	}, true); err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}

	var stderr bytes.Buffer
	bridge := New(Options{
		Store:          store,
		RequestTimeout: 10 * time.Second,
		LoginTimeout:   30 * time.Second,
		NoAutoConnect:  true,
		NoBrowser:      true,
		Stderr:         &stderr,
	})
	// With NoAutoConnect=true, TryAutoConnect must NOT auto-connect even though a saved profile exists.
	bridge.TryAutoConnect(ctx, "")
	session := connectTestBridge(t, bridge)

	status := decodeToolJSON(t, mustCallTool(t, session, toolStatus, nil))
	if status["connected"] != false {
		t.Fatalf("expected disconnected with NoAutoConnect=true, got %v", status)
	}

	// Selecting saved envA connects immediately.
	setA := decodeToolJSON(t, mustCallTool(t, session, toolSetEnvironment, map[string]any{"profile": "staging"}))
	if setA["status"] != "connected" || setA["environment"] != envA.server.URL {
		t.Fatalf("expected immediate connect for saved staging profile, got %v", setA)
	}

	// Switch to envB (not logged in) -> manual callbackUrl paste (Docker/remote LibreChat fallback).
	setB := decodeToolJSON(t, mustCallTool(t, session, toolSetEnvironment, map[string]any{
		"instanceUrl": envB.server.URL,
		"profile":     "prod",
	}))
	if setB["status"] != "auth_required" {
		t.Fatalf("expected auth_required for envB, got %v", setB)
	}

	startB := decodeToolJSON(t, mustCallTool(t, session, toolOAuthStart, nil))
	redirectB, stateB := envB.setChallengeFromAuthURL(t, startB["authorizationUrl"].(string))

	pastedCB, _ := url.Parse(redirectB)
	q := pastedCB.Query()
	q.Set("code", envB.expectedCode)
	q.Set("state", stateB)
	q.Set("iss", envB.server.URL+"/auth/connect")
	pastedCB.RawQuery = q.Encode()

	compB := decodeToolJSON(t, mustCallTool(t, session, toolOAuthComplete, map[string]any{
		"callbackUrl": pastedCB.String(),
	}))
	if compB["status"] != "connected" || compB["environment"] != envB.server.URL {
		t.Fatalf("manual oauth_complete envB unexpected: %v", compB)
	}

	resB := mustCallTool(t, session, "list_projects", nil)
	if sc, ok := resB.StructuredContent.(map[string]any); !ok || sc["instance"] != "prod" {
		t.Fatalf("envB list_projects StructuredContent = %#v, want instance=prod", resB.StructuredContent)
	}

	// Logout disconnects, removes upstream tools, and deletes stored credentials.
	logoutData := decodeToolJSON(t, mustCallTool(t, session, toolLogout, map[string]any{"deleteCredentials": true}))
	if logoutData["credentialsDeleted"] != true {
		t.Fatalf("expected credentialsDeleted=true, got %v", logoutData)
	}

	toolsAfter, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools after logout: %v", err)
	}
	for _, tool := range toolsAfter.Tools {
		if tool.Name == "list_projects" {
			t.Fatal("upstream tool list_projects still present after logout")
		}
	}
}

func TestSanitizeToolPreventsAddToolPanic(_ *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1.0.0"}, nil)
	badTools := []*mcp.Tool{
		{Name: "nil_schema", InputSchema: nil},
		{Name: "empty_map_schema", InputSchema: map[string]any{}},
		{Name: "non_object_schema", InputSchema: map[string]any{"type": "string"}},
	}
	for _, bt := range badTools {
		sanitized := sanitizeTool(bt)
		srv.AddTool(sanitized, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	}
}

func mustCallTool(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%q) error = %v", name, err)
	}
	if res.IsError {
		t.Fatalf("CallTool(%q) returned IsError: %+v", name, res)
	}
	return res
}

func TestBridgeManualCallbackRetryDoesNotDestroySession(t *testing.T) {
	ctx := context.Background()
	env := newMockPolarioInstance(t, "docker-remote")
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))

	bridge := New(Options{
		Store:          store,
		RequestTimeout: 10 * time.Second,
		LoginTimeout:   30 * time.Second,
		NoAutoConnect:  true,
		NoBrowser:      true,
		Stderr:         io.Discard,
	})
	session := connectTestBridge(t, bridge)

	mustCallTool(t, session, toolSetEnvironment, map[string]any{
		"instanceUrl": env.server.URL,
		"profile":     "docker-remote",
	})
	start := decodeToolJSON(t, mustCallTool(t, session, toolOAuthStart, nil))
	redirectURI, state := env.setChallengeFromAuthURL(t, start["authorizationUrl"].(string))

	// 1. Wrong state in pasted callbackUrl must return IsError without killing the session.
	badCB, _ := url.Parse(redirectURI)
	badQ := badCB.Query()
	badQ.Set("code", env.expectedCode)
	badQ.Set("state", "wrong-state")
	badQ.Set("iss", env.server.URL+"/auth/connect")
	badCB.RawQuery = badQ.Encode()

	badRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      toolOAuthComplete,
		Arguments: map[string]any{"callbackUrl": badCB.String()},
	})
	if err != nil || !badRes.IsError {
		t.Fatalf("expected IsError for wrong state, got res=%+v err=%v", badRes, err)
	}

	// 2. Typo in raw code must also keep the session alive.
	typoRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      toolOAuthComplete,
		Arguments: map[string]any{"code": "typo-code"},
	})
	if err != nil || !typoRes.IsError {
		t.Fatalf("expected IsError for typo code, got res=%+v err=%v", typoRes, err)
	}

	// polario_status must still report an active, non-finalized pendingOAuth.
	status := decodeToolJSON(t, mustCallTool(t, session, toolStatus, nil))
	pendingInfo, ok := status["pendingOAuth"].(map[string]any)
	if !ok || pendingInfo["finalized"] != false {
		t.Fatalf("expected active non-finalized pendingOAuth after recoverable mistakes, got %v", status)
	}

	// 3. Valid callbackUrl now succeeds on the very same session.
	goodCB, _ := url.Parse(redirectURI)
	goodQ := goodCB.Query()
	goodQ.Set("code", env.expectedCode)
	goodQ.Set("state", state)
	goodQ.Set("iss", env.server.URL+"/auth/connect")
	goodCB.RawQuery = goodQ.Encode()

	comp := decodeToolJSON(t, mustCallTool(t, session, toolOAuthComplete, map[string]any{
		"callbackUrl": goodCB.String(),
	}))
	if comp["status"] != "connected" || comp["environment"] != env.server.URL {
		t.Fatalf("expected connected after retry, got %v", comp)
	}
}

func TestBridgeExpiredPendingOAuthCleanedUp(t *testing.T) {
	env := newMockPolarioInstance(t, "expiring")
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))

	bridge := New(Options{
		Store:          store,
		RequestTimeout: 10 * time.Second,
		LoginTimeout:   250 * time.Millisecond,
		NoAutoConnect:  true,
		NoBrowser:      true,
		Stderr:         io.Discard,
	})
	session := connectTestBridge(t, bridge)

	mustCallTool(t, session, toolSetEnvironment, map[string]any{
		"instanceUrl": env.server.URL,
		"profile":     "expiring",
	})
	mustCallTool(t, session, toolOAuthStart, nil)

	time.Sleep(350 * time.Millisecond)

	status := decodeToolJSON(t, mustCallTool(t, session, toolStatus, nil))
	if _, hasPending := status["pendingOAuth"]; hasPending {
		t.Fatalf("expected expired pendingOAuth to be cleared, got %v", status)
	}
}

func TestBridgeManualCompleteSurvivesRequestCancel(t *testing.T) {
	env := newMockPolarioInstance(t, "slow-connect")

	// Delay upstream MCP initialize/list slightly so the tool request ctx cancels mid-connect.
	mcpEntered := make(chan struct{}, 1)
	releaseMCP := make(chan struct{})
	var once sync.Once
	env.mu.Lock()
	env.onMCPRequest = func(_ http.ResponseWriter, _ *http.Request) bool {
		once.Do(func() {
			mcpEntered <- struct{}{}
			<-releaseMCP
		})
		return false
	}
	env.mu.Unlock()

	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))
	bridge := New(Options{
		Store:          store,
		RequestTimeout: 10 * time.Second,
		LoginTimeout:   30 * time.Second,
		NoAutoConnect:  true,
		NoBrowser:      true,
		Stderr:         io.Discard,
	})
	session := connectTestBridge(t, bridge)

	mustCallTool(t, session, toolSetEnvironment, map[string]any{
		"instanceUrl": env.server.URL,
		"profile":     "slow-connect",
	})
	start := decodeToolJSON(t, mustCallTool(t, session, toolOAuthStart, nil))
	redirectURI, state := env.setChallengeFromAuthURL(t, start["authorizationUrl"].(string))

	goodCB, _ := url.Parse(redirectURI)
	goodQ := goodCB.Query()
	goodQ.Set("code", env.expectedCode)
	goodQ.Set("state", state)
	goodQ.Set("iss", env.server.URL+"/auth/connect")
	goodCB.RawQuery = goodQ.Encode()

	reqCtx, reqCancel := context.WithCancel(context.Background())
	callDone := make(chan error, 1)
	go func() {
		_, err := session.CallTool(reqCtx, &mcp.CallToolParams{
			Name:      toolOAuthComplete,
			Arguments: map[string]any{"callbackUrl": goodCB.String()},
		})
		callDone <- err
	}()

	select {
	case <-mcpEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for upstream MCP connect")
	}

	// Cancel the tool-call request context while connectProfile is blocked, then unblock upstream.
	reqCancel()
	if callErr := <-callDone; callErr != nil && !errors.Is(callErr, context.Canceled) {
		t.Fatalf("unexpected CallTool error after cancel: %v", callErr)
	}
	close(releaseMCP)

	// Bridge must finish connecting in the background and become connected.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status := decodeToolJSON(t, mustCallTool(t, session, toolStatus, nil))
		if status["connected"] == true {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("bridge did not finish connecting after request context cancellation")
}

func TestBridgeReconnectsAfterBrokenUpstreamSession(t *testing.T) {
	ctx := context.Background()
	env := newMockPolarioInstance(t, "reconnect")
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))

	if err := store.UpsertProfile(config.Profile{
		Name:        "reconnect",
		InstanceURL: env.server.URL,
		Resource:    env.server.URL + "/api/mcp",
		AccessToken: env.expectedAccessToken,
		ExpiresAt:   time.Now().Add(1 * time.Hour).Unix(),
		Scope:       auth.ScopeMCPTools,
	}, true); err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}

	bridge := New(Options{
		Store:          store,
		RequestTimeout: 10 * time.Second,
		LoginTimeout:   30 * time.Second,
		NoAutoConnect:  true,
		NoBrowser:      true,
		Stderr:         io.Discard,
	})
	session := connectTestBridge(t, bridge)

	mustCallTool(t, session, toolSetEnvironment, map[string]any{"profile": "reconnect"})

	// Sanity check: initial tool call succeeds.
	mustCallTool(t, session, "list_projects", nil)

	// Simulate an upstream transport failure that kills the MaxRetries: -1 SDK session.
	var failNext atomic.Bool
	failNext.Store(true)
	env.mu.Lock()
	env.onMCPRequest = func(w http.ResponseWriter, _ *http.Request) bool {
		if failNext.Swap(false) {
			hj, ok := w.(http.Hijacker)
			if ok {
				conn, _, err := hj.Hijack()
				if err == nil {
					_ = conn.Close()
					return true
				}
			}
			http.Error(w, "upstream crash", http.StatusBadGateway)
			return true
		}
		return false
	}
	env.mu.Unlock()

	// First call hits the dropped connection and evicts the dead client.
	failedRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_projects"})
	if err != nil {
		t.Fatalf("unexpected transport error on MCP bridge: %v", err)
	}
	if !failedRes.IsError {
		t.Fatalf("expected IsError on dropped upstream connection, got %+v", failedRes)
	}

	// Next call must transparently reconnect and succeed.
	recovered := mustCallTool(t, session, "list_projects", nil)
	if sc, ok := recovered.StructuredContent.(map[string]any); !ok || sc["instance"] != "reconnect" {
		t.Fatalf("recovered list_projects StructuredContent = %#v, want instance=reconnect", recovered.StructuredContent)
	}

	// Also verify skill read succeeds after recovery.
	skillRes := decodeToolJSON(t, mustCallTool(t, session, toolMCPSkills, map[string]any{"name": "event-bootstrap"}))
	if !strings.Contains(skillRes["content"].(string), "Bootstrap for reconnect") {
		t.Fatalf("unexpected skill content after reconnect: %v", skillRes)
	}
}
