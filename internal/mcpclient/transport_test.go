package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
)

func newTestStore(t *testing.T, profile config.Profile) *config.Store {
	t.Helper()
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))
	if err := store.UpsertProfile(profile, true); err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}
	return store
}

func TestTokenManager_ProactiveRefreshPersistsRotatedToken(t *testing.T) {
	var refreshCalls atomic.Int32
	baseTime := time.Unix(1_700_000_000, 0)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth/connect/token" {
			http.NotFound(w, r)
			return
		}
		refreshCalls.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if got := r.Form.Get("grant_type"); got != auth.GrantTypeRefreshToken {
			t.Errorf("grant_type = %q, want %q", got, auth.GrantTypeRefreshToken)
		}
		if got := r.Form.Get("refresh_token"); got != "rt-initial" {
			t.Errorf("refresh_token = %q, want %q", got, "rt-initial")
		}
		if got := r.Form.Get("client_id"); got != "cli-123" {
			t.Errorf("client_id = %q, want %q", got, "cli-123")
		}
		if got := r.Form.Get("resource"); got != "https://example.polario.app/api/mcp" {
			t.Errorf("resource = %q, want %q", got, "https://example.polario.app/api/mcp")
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "at-rotated",
			"refresh_token": "rt-rotated",
			"expires_in":    900,
			"scope":         "mcp:tools",
			"token_type":    "Bearer",
		})
	}))
	defer srv.Close()

	profile := config.Profile{
		Name:          "prod",
		InstanceURL:   "https://example.polario.app",
		Resource:      "https://example.polario.app/api/mcp",
		TokenEndpoint: srv.URL + "/auth/connect/token",
		ClientID:      "cli-123",
		AccessToken:   "at-initial",
		RefreshToken:  "rt-initial",
		ExpiresAt:     baseTime.Unix() + 30, // within 60s skew
		Scope:         "mcp:tools",
	}
	store := newTestStore(t, profile)

	tm := NewTokenManager(store, profile, srv.Client())

	// Cached token is returned when outside the 60s skew window.
	tm.now = func() time.Time { return baseTime.Add(-120 * time.Second) }
	tok, err := tm.AccessToken(context.Background(), false)
	if err != nil {
		t.Fatalf("AccessToken (cached): %v", err)
	}
	if tok != "at-initial" {
		t.Fatalf("cached token = %q, want %q", tok, "at-initial")
	}
	if got := refreshCalls.Load(); got != 0 {
		t.Fatalf("refreshCalls = %d, want 0", got)
	}

	// Within 60s skew -> proactive refresh.
	tm.now = func() time.Time { return baseTime }
	tok, err = tm.AccessToken(context.Background(), false)
	if err != nil {
		t.Fatalf("AccessToken (proactive refresh): %v", err)
	}
	if tok != "at-rotated" {
		t.Fatalf("refreshed token = %q, want %q", tok, "at-rotated")
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("refreshCalls = %d, want 1", got)
	}

	snap := tm.Profile()
	if snap.RefreshToken != "rt-rotated" {
		t.Fatalf("in-memory RefreshToken = %q, want %q", snap.RefreshToken, "rt-rotated")
	}

	persisted, err := store.ResolveProfile("prod")
	if err != nil {
		t.Fatalf("ResolveProfile: %v", err)
	}
	if persisted.AccessToken != "at-rotated" {
		t.Fatalf("persisted AccessToken = %q, want %q", persisted.AccessToken, "at-rotated")
	}
	if persisted.RefreshToken != "rt-rotated" {
		t.Fatalf("persisted RefreshToken = %q, want %q", persisted.RefreshToken, "rt-rotated")
	}
}

func TestTokenManager_MissingRefreshTokenReturnsErrAuthExpired(t *testing.T) {
	baseTime := time.Unix(1_700_000_000, 0)
	profile := config.Profile{
		Name:        "prod",
		AccessToken: "at-expired",
		ExpiresAt:   baseTime.Unix() - 10,
	}
	tm := NewTokenManager(nil, profile, nil)
	tm.now = func() time.Time { return baseTime }

	_, err := tm.AccessToken(context.Background(), false)
	if !errors.Is(err, auth.ErrAuthExpired) {
		t.Fatalf("err = %v, want errors.Is(_, auth.ErrAuthExpired)", err)
	}
}

func TestTokenManager_ConcurrentAccessTokenSerializesRefresh(t *testing.T) {
	var refreshCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refreshCalls.Add(1)
		time.Sleep(25 * time.Millisecond)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "at-concurrent-new",
			"refresh_token": "rt-concurrent-new",
			"expires_in":    900,
			"scope":         "mcp:tools",
		})
	}))
	defer srv.Close()

	profile := config.Profile{
		Name:          "prod",
		InstanceURL:   "https://example.polario.app",
		Resource:      "https://example.polario.app/api/mcp",
		TokenEndpoint: srv.URL + "/auth/connect/token",
		ClientID:      "cli-123",
		AccessToken:   "at-old",
		RefreshToken:  "rt-old",
		ExpiresAt:     time.Now().Unix() - 10,
	}
	store := newTestStore(t, profile)
	tm := NewTokenManager(store, profile, srv.Client())

	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	tokens := make(chan string, workers)

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			tok, err := tm.AccessToken(context.Background(), false)
			if err != nil {
				errs <- err
				return
			}
			tokens <- tok
		}()
	}

	close(start)
	wg.Wait()
	close(errs)
	close(tokens)

	for err := range errs {
		t.Fatalf("concurrent AccessToken error: %v", err)
	}
	for tok := range tokens {
		if tok != "at-concurrent-new" {
			t.Fatalf("got token %q, want %q", tok, "at-concurrent-new")
		}
	}

	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("refresh endpoint hit %d times, want exactly 1", got)
	}

	persisted, err := store.ResolveProfile("prod")
	if err != nil {
		t.Fatalf("ResolveProfile: %v", err)
	}
	if persisted.RefreshToken != "rt-concurrent-new" {
		t.Fatalf("persisted RefreshToken = %q, want %q", persisted.RefreshToken, "rt-concurrent-new")
	}
}

func TestBearerRoundTripper_RetriesPOSTWithJSONBodyOn401(t *testing.T) {
	var (
		mcpCalls     atomic.Int32
		refreshCalls atomic.Int32
		mu           sync.Mutex
		seenBodies   []string
		seenAuths    []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/connect/token":
			refreshCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "at-fresh",
				"refresh_token": "rt-fresh",
				"expires_in":    900,
				"scope":         "mcp:tools",
			})
		case "/api/mcp":
			callNum := mcpCalls.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read mcp body: %v", err)
				http.Error(w, "read error", http.StatusInternalServerError)
				return
			}
			mu.Lock()
			seenBodies = append(seenBodies, string(body))
			seenAuths = append(seenAuths, r.Header.Get("Authorization"))
			mu.Unlock()

			if callNum == 1 {
				http.Error(w, "expired", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	profile := config.Profile{
		Name:          "prod",
		InstanceURL:   srv.URL,
		Resource:      srv.URL + "/api/mcp",
		TokenEndpoint: srv.URL + "/auth/connect/token",
		ClientID:      "cli-123",
		AccessToken:   "at-stale",
		RefreshToken:  "rt-old",
		ExpiresAt:     time.Now().Unix() + 600, // not expired locally, server returns 401
	}
	store := newTestStore(t, profile)
	tm := NewTokenManager(store, profile, srv.Client())
	client := &http.Client{
		Transport: newBearerRoundTripper(srv.Client().Transport, tm),
	}

	payload := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/api/mcp", bytes.NewBufferString(payload))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	respBody, _ := io.ReadAll(resp.Body)
	if string(respBody) != `{"ok":true}` {
		t.Fatalf("response body = %q, want %q", string(respBody), `{"ok":true}`)
	}

	if got := mcpCalls.Load(); got != 2 {
		t.Fatalf("mcpCalls = %d, want 2", got)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("refreshCalls = %d, want 1", got)
	}
	if len(seenBodies) != 2 || seenBodies[0] != payload || seenBodies[1] != payload {
		t.Fatalf("seenBodies = %#v, want both equal to %q", seenBodies, payload)
	}
	if len(seenAuths) != 2 || seenAuths[0] != "Bearer at-stale" || seenAuths[1] != "Bearer at-fresh" {
		t.Fatalf("seenAuths = %#v, want [Bearer at-stale, Bearer at-fresh]", seenAuths)
	}

	persisted, err := store.ResolveProfile("prod")
	if err != nil {
		t.Fatalf("ResolveProfile: %v", err)
	}
	if persisted.RefreshToken != "rt-fresh" {
		t.Fatalf("persisted RefreshToken = %q, want %q", persisted.RefreshToken, "rt-fresh")
	}
}

func TestBearerRoundTripper_ReturnsErrAuthExpiredWhenRetryStill401(t *testing.T) {
	var (
		mcpCalls     atomic.Int32
		refreshCalls atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/connect/token":
			refreshCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "at-still-rejected",
				"refresh_token": "rt-rotated",
				"expires_in":    900,
			})
		case "/api/mcp":
			mcpCalls.Add(1)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	profile := config.Profile{
		Name:          "prod",
		InstanceURL:   srv.URL,
		Resource:      srv.URL + "/api/mcp",
		TokenEndpoint: srv.URL + "/auth/connect/token",
		ClientID:      "cli-123",
		AccessToken:   "at-stale",
		RefreshToken:  "rt-old",
		ExpiresAt:     time.Now().Unix() + 600,
	}
	store := newTestStore(t, profile)
	tm := NewTokenManager(store, profile, srv.Client())
	client := &http.Client{
		Transport: newBearerRoundTripper(srv.Client().Transport, tm),
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/api/mcp", bytes.NewBufferString(`{"id":1}`))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}

	resp, err := client.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, auth.ErrAuthExpired) {
		t.Fatalf("err = %v, want errors.Is(_, auth.ErrAuthExpired)", err)
	}
	if got := mcpCalls.Load(); got != 2 {
		t.Fatalf("mcpCalls = %d, want 2 (initial + single retry)", got)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("refreshCalls = %d, want 1", got)
	}
}

func TestClient_EndToEndWithMCPServer(t *testing.T) {
	server := mcp.NewServer(
		&mcp.Implementation{Name: "polario-mcp-test", Version: "1.0.0"},
		&mcp.ServerOptions{Instructions: "Use Polario tools wisely."},
	)

	server.AddTool(&mcp.Tool{
		Name:        "ping_tool",
		Description: "Echoes a message",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"msg": map[string]any{"type": "string"},
			},
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "pong"}},
		}, nil
	})

	server.AddResource(&mcp.Resource{
		URI:      "polario://skills/bulk-import",
		Name:     "bulk-import",
		MIMEType: "text/markdown",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{URI: req.Params.URI, MIMEType: "text/markdown", Text: "# Bulk Import"},
				{URI: req.Params.URI, MIMEType: "text/markdown", Text: "Split into chunks of 100."},
			},
		}, nil
	})
	server.AddResource(&mcp.Resource{
		URI:      "polario://other/readme",
		Name:     "readme",
		MIMEType: "text/plain",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{URI: req.Params.URI, Text: "ignored"},
			},
		}, nil
	})

	server.AddPrompt(&mcp.Prompt{
		Name:        "greet",
		Description: "Greeting prompt",
		Arguments:   []*mcp.PromptArgument{{Name: "who", Required: true}},
	}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{
			Description: "Greeting",
			Messages: []*mcp.PromptMessage{
				{Role: "user", Content: &mcp.TextContent{Text: "Hello " + req.Params.Arguments["who"]}},
			},
		}, nil
	})

	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/connect/token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "at-valid",
				"refresh_token": "rt-valid",
				"expires_in":    900,
			})
		case "/api/mcp":
			if r.Header.Get("Authorization") != "Bearer at-valid" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			mcpHandler.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	profile := config.Profile{
		Name:          "local",
		InstanceURL:   srv.URL,
		Resource:      srv.URL + "/api/mcp",
		TokenEndpoint: srv.URL + "/auth/connect/token",
		ClientID:      "cli-123",
		AccessToken:   "at-stale",
		RefreshToken:  "rt-old",
		ExpiresAt:     time.Now().Unix() + 600,
	}
	store := newTestStore(t, profile)

	ctx := context.Background()
	client, err := Connect(ctx, store, profile, 5*time.Second)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = client.Close() }()

	if client.TokenManager() == nil {
		t.Fatal("TokenManager() returned nil")
	}
	if got := client.Instructions(); got != "Use Polario tools wisely." {
		t.Fatalf("Instructions() = %q, want %q", got, "Use Polario tools wisely.")
	}
	if info := client.ServerInfo(); info == nil || info.Name != "polario-mcp-test" {
		t.Fatalf("ServerInfo() = %#v, want polario-mcp-test", info)
	}

	tools, err := client.ListTools(ctx)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "ping_tool" {
		t.Fatalf("ListTools = %#v, want [ping_tool]", tools)
	}

	described, err := client.DescribeTool(ctx, "ping_tool")
	if err != nil || described.Name != "ping_tool" {
		t.Fatalf("DescribeTool(ping_tool) = (%v, %v)", described, err)
	}
	if _, err := client.DescribeTool(ctx, "missing_tool"); err == nil {
		t.Fatal("DescribeTool(missing_tool) expected error, got nil")
	}

	callRes, err := client.CallTool(ctx, "ping_tool", map[string]any{"msg": "hi"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if len(callRes.Content) != 1 {
		t.Fatalf("CallTool content len = %d, want 1", len(callRes.Content))
	}

	skills, err := client.ListSkills(ctx)
	if err != nil {
		t.Fatalf("ListSkills: %v", err)
	}
	if len(skills) != 1 || skills[0].URI != "polario://skills/bulk-import" {
		t.Fatalf("ListSkills = %#v, want only polario://skills/bulk-import", skills)
	}

	skillText, err := client.GetSkill(ctx, "bulk-import")
	if err != nil {
		t.Fatalf("GetSkill(short): %v", err)
	}
	wantSkill := "# Bulk Import\nSplit into chunks of 100."
	if skillText != wantSkill {
		t.Fatalf("GetSkill = %q, want %q", skillText, wantSkill)
	}

	skillTextFull, err := client.GetSkill(ctx, "polario://skills/bulk-import")
	if err != nil || skillTextFull != wantSkill {
		t.Fatalf("GetSkill(full URI) = (%q, %v), want %q", skillTextFull, err, wantSkill)
	}

	prompts, err := client.ListPrompts(ctx)
	if err != nil {
		t.Fatalf("ListPrompts: %v", err)
	}
	if len(prompts) != 1 || prompts[0].Name != "greet" {
		t.Fatalf("ListPrompts = %#v, want [greet]", prompts)
	}

	promptRes, err := client.GetPrompt(ctx, "greet", map[string]string{"who": "Polario"})
	if err != nil {
		t.Fatalf("GetPrompt: %v", err)
	}
	if len(promptRes.Messages) != 1 {
		t.Fatalf("GetPrompt messages len = %d, want 1", len(promptRes.Messages))
	}
}

func TestTokenManager_UnknownExpiryAndShortLivedTokens(t *testing.T) {
	baseTime := time.Unix(1_700_000_000, 0)

	// 1. ExpiresAt == 0 (omitted expires_in) without refresh token is usable until 401.
	tmNoExpiry := NewTokenManager(nil, config.Profile{
		Name:        "no-expiry",
		AccessToken: "at-no-expiry",
		ExpiresAt:   0,
	}, nil)
	tmNoExpiry.now = func() time.Time { return baseTime }

	tok, err := tmNoExpiry.AccessToken(context.Background(), false)
	if err != nil || tok != "at-no-expiry" {
		t.Fatalf("AccessToken(ExpiresAt=0) = (%q, %v), want (at-no-expiry, nil)", tok, err)
	}
	if _, err := tmNoExpiry.AccessToken(context.Background(), true); !errors.Is(err, auth.ErrAuthExpired) {
		t.Fatalf("forced refresh without refresh token = %v, want ErrAuthExpired", err)
	}

	// 2. Short-lived token (<= 60s) without refresh token stays usable until actual expiry.
	tmShortNoRT := NewTokenManager(nil, config.Profile{
		Name:        "short-no-rt",
		AccessToken: "at-short",
		ExpiresAt:   baseTime.Unix() + 30,
	}, nil)
	tmShortNoRT.now = func() time.Time { return baseTime }

	tok, err = tmShortNoRT.AccessToken(context.Background(), false)
	if err != nil || tok != "at-short" {
		t.Fatalf("AccessToken(short, no RT) = (%q, %v), want (at-short, nil)", tok, err)
	}
	tmShortNoRT.now = func() time.Time { return baseTime.Add(31 * time.Second) }
	if _, err := tmShortNoRT.AccessToken(context.Background(), false); !errors.Is(err, auth.ErrAuthExpired) {
		t.Fatalf("AccessToken(after short expiry) = %v, want ErrAuthExpired", err)
	}

	// 3. Short-lived token returned from Refresh does not loop-refresh on consecutive calls
	// and preserves the profile's custom scope.
	var (
		refreshCalls atomic.Int32
		seenScope    string
		mu           sync.Mutex
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshCalls.Add(1)
		_ = r.ParseForm()
		mu.Lock()
		seenScope = r.Form.Get("scope")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "at-short-rotated",
			"refresh_token": "rt-short-rotated",
			"expires_in":    30,
			"scope":         "mcp:tools custom:write",
			"token_type":    "Bearer",
		})
	}))
	defer srv.Close()

	tmShort := NewTokenManager(nil, config.Profile{
		Name:          "short-rt",
		TokenEndpoint: srv.URL,
		ClientID:      "cli-123",
		Resource:      "https://example.polario.app/api/mcp",
		AccessToken:   "at-old",
		RefreshToken:  "rt-old",
		ExpiresAt:     time.Now().Unix() - 10,
		Scope:         "mcp:tools custom:write",
	}, srv.Client())

	tok1, err := tmShort.AccessToken(context.Background(), false)
	if err != nil || tok1 != "at-short-rotated" {
		t.Fatalf("first short refresh = (%q, %v), want (at-short-rotated, nil)", tok1, err)
	}
	tok2, err := tmShort.AccessToken(context.Background(), false)
	if err != nil || tok2 != "at-short-rotated" {
		t.Fatalf("second AccessToken after short refresh = (%q, %v), want (at-short-rotated, nil)", tok2, err)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("refreshCalls = %d, want 1 (should not spin-refresh short-lived tokens)", got)
	}
	mu.Lock()
	gotScope := seenScope
	mu.Unlock()
	if gotScope != "mcp:tools custom:write" {
		t.Errorf("refresh scope = %q, want %q", gotScope, "mcp:tools custom:write")
	}
}
