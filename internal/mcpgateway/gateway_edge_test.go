package mcpgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/auth"
)

func TestGatewayUpstreamTransparentRefreshAndPersistence(t *testing.T) {
	t.Parallel()
	polario := newMockPolarioInstance(t, "refresh")
	statePath := filepath.Join(t.TempDir(), "gateway-state.json")

	store, err := OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	_, gwSrv := startTestGateway(t, func(baseURL string) Options {
		return Options{PublicURL: baseURL, Store: store, Stderr: io.Discard}
	})

	tok := runBrowserOAuthFlow(t, gwSrv.URL, polario.server.URL, auth.TokenEndpointAuthNone)
	session := connectTestMCPClient(t, gwSrv.URL+"/mcp", tok.AccessToken)

	grantBefore, ok := store.FindGrantByAccessToken(tok.AccessToken)
	if !ok {
		t.Fatal("expected grant in store")
	}

	// Invalidate upstream access token so concurrent tool calls all hit 401.
	polario.invalidateAccessTokens()

	var wg sync.WaitGroup
	errCh := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, callErr := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_projects"})
			if callErr != nil {
				errCh <- callErr
				return
			}
			if res.IsError {
				errCh <- context.DeadlineExceeded
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for callErr := range errCh {
		t.Fatalf("concurrent refreshed CallTool failed: %v", callErr)
	}

	if got := polario.refreshCount(); got != 1 {
		t.Errorf("upstream refreshCount = %d, want 1 (deduplicated across 4 concurrent 401s)", got)
	}

	// Verify rotated upstream token was persisted to disk via OnRefresh.
	reloaded, err := OpenStore(statePath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	grantAfter, ok := reloaded.GetGrant(grantBefore.ID)
	if !ok {
		t.Fatal("expected grant after reload")
	}
	if grantAfter.Upstream.RefreshToken == grantBefore.Upstream.RefreshToken {
		t.Errorf("expected upstream refresh token to rotate and persist; still %q", grantAfter.Upstream.RefreshToken)
	}
}

func TestGatewayBrokenUpstreamRuntimeEvictsAndRecovers(t *testing.T) {
	t.Parallel()
	polario := newMockPolarioInstance(t, "recover")
	_, gwSrv := startTestGateway(t, func(baseURL string) Options {
		return Options{PublicURL: baseURL, Stderr: io.Discard}
	})

	tok := runBrowserOAuthFlow(t, gwSrv.URL, polario.server.URL, auth.TokenEndpointAuthNone)
	sess := connectTestMCPClient(t, gwSrv.URL+"/mcp", tok.AccessToken)

	// Inject a transient 502 on the upstream /api/mcp endpoint.
	polario.setFailMCPOnce(true)
	res1, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_projects"})
	if err == nil && (res1 == nil || !res1.IsError) {
		t.Fatalf("expected first CallTool to fail on 502, got res=%+v", res1)
	}

	// Because the broken runtime was evicted, the very next call must reconnect and succeed.
	res2, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_projects"})
	if err != nil || res2.IsError {
		t.Fatalf("expected recovery on second CallTool, err=%v res=%+v", err, res2)
	}
	tc, ok := res2.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(tc.Text, "recover-proj-1") {
		t.Fatalf("unexpected recovered output: %+v", res2.Content)
	}
}

func TestGatewayUpstreamAuthExpiredEvictsGrant(t *testing.T) {
	t.Parallel()

	t.Run("during initial ensureGrantRuntime returns 401", func(t *testing.T) {
		t.Parallel()
		polario := newMockPolarioInstance(t, "exp-connect")
		_, gwSrv := startTestGateway(t, func(baseURL string) Options {
			return Options{PublicURL: baseURL, Stderr: io.Discard}
		})
		tok := runBrowserOAuthFlow(t, gwSrv.URL, polario.server.URL, auth.TokenEndpointAuthNone)

		polario.invalidateAccessTokens()
		polario.setExpireRefresh(true)

		req, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/mcp", bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /mcp: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", resp.StatusCode)
		}
		if !strings.Contains(resp.Header.Get("WWW-Authenticate"), "resource_metadata=") {
			t.Errorf("missing resource_metadata in WWW-Authenticate: %q", resp.Header.Get("WWW-Authenticate"))
		}
	})

	cases := []struct {
		name string
		call func(sess *mcp.ClientSession) error
	}{
		{
			name: "CallTool",
			call: func(sess *mcp.ClientSession) error {
				res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_projects"})
				if err == nil && res != nil && !res.IsError {
					return context.DeadlineExceeded
				}
				return nil
			},
		},
		{
			name: "ReadResource",
			call: func(sess *mcp.ClientSession) error {
				_, err := sess.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "polario://skills/event-bootstrap"})
				if err == nil {
					return context.DeadlineExceeded
				}
				return nil
			},
		},
		{
			name: "GetPrompt",
			call: func(sess *mcp.ClientSession) error {
				_, err := sess.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: "bootstrap_event"})
				if err == nil {
					return context.DeadlineExceeded
				}
				return nil
			},
		},
	}

	for _, tc := range cases {
		t.Run("during "+tc.name+" deletes grant so next /mcp returns 401", func(t *testing.T) {
			t.Parallel()
			polario := newMockPolarioInstance(t, "exp-"+tc.name)
			_, gwSrv := startTestGateway(t, func(baseURL string) Options {
				return Options{PublicURL: baseURL, Stderr: io.Discard}
			})
			tok := runBrowserOAuthFlow(t, gwSrv.URL, polario.server.URL, auth.TokenEndpointAuthNone)
			sess := connectTestMCPClient(t, gwSrv.URL+"/mcp", tok.AccessToken)

			polario.invalidateAccessTokens()
			polario.setExpireRefresh(true)

			if err := tc.call(sess); err != nil {
				t.Fatalf("expected failure on expired upstream during %s: %v", tc.name, err)
			}

			req, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/mcp", bytes.NewReader([]byte(`{}`)))
			req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("follow-up POST /mcp: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("follow-up /mcp status = %d, want 401", resp.StatusCode)
			}
		})
	}
}

func TestGatewayServeGracefulShutdownStoreRollbackAndSSRF(t *testing.T) {
	t.Parallel()

	t.Run("Serve graceful shutdown", func(t *testing.T) {
		t.Parallel()
		gw, err := New(Options{PublicURL: "http://127.0.0.1:8080", Stderr: io.Discard})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			errCh <- gw.Serve(ctx, "127.0.0.1:0")
		}()
		time.Sleep(50 * time.Millisecond)
		cancel()
		select {
		case serveErr := <-errCh:
			if serveErr != nil {
				t.Fatalf("Serve() returned error on graceful cancel: %v", serveErr)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Serve() did not shut down within timeout")
		}
	})

	t.Run("Store rolls back in-memory state on persistence failure", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		blocker := filepath.Join(tmpDir, "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatalf("write blocker: %v", err)
		}
		store, err := OpenStore("")
		if err != nil {
			t.Fatalf("OpenStore: %v", err)
		}
		if err := store.SaveGrant(Grant{
			ID:               "g1",
			AccessTokenHash:  hashToken("at-1"),
			RefreshTokenHash: hashToken("rt-1"),
		}); err != nil {
			t.Fatalf("seed grant: %v", err)
		}
		store.path = filepath.Join(blocker, "nested", "state.json")

		_, _, err = store.RotateGrantTokens(TokenRotation{
			GrantID:             "g1",
			ExpectedRefreshHash: hashToken("rt-1"),
			NewAccessHash:       hashToken("at-2"),
			NewRefreshHash:      hashToken("rt-2"),
		})
		if err == nil {
			t.Fatal("expected persistence error from RotateGrantTokens")
		}
		if _, ok := store.FindGrantByRefreshToken("rt-1"); !ok {
			t.Fatal("expected in-memory RefreshTokenHash to be rolled back after disk failure")
		}
	})

	t.Run("Discovery SSRF blocked by policy", func(t *testing.T) {
		t.Parallel()
		evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/.well-known/oauth-protected-resource/api/mcp":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"resource":              "http://169.254.169.254/latest/meta-data",
					"authorization_servers": []string{"http://" + r.Host + "/auth/connect"},
					"scopes_supported":      []string{auth.ScopeMCPTools},
				})
			case "/.well-known/oauth-authorization-server/auth/connect":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"issuer":                           "http://" + r.Host + "/auth/connect",
					"authorization_endpoint":           "http://" + r.Host + "/auth/authorize",
					"token_endpoint":                   "http://" + r.Host + "/auth/token",
					"registration_endpoint":            "http://169.254.169.254/register",
					"code_challenge_methods_supported": []string{auth.CodeChallengeMethodS256},
					"scopes_supported":                 []string{auth.ScopeMCPTools},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(evil.Close)

		_, gwSrv := startTestGateway(t, func(baseURL string) Options {
			return Options{PublicURL: baseURL, Stderr: io.Discard}
		})
		const redirectURI = "https://librechat.example.com/cb"
		cid, _ := registerTestClient(t, gwSrv.URL, redirectURI, auth.TokenEndpointAuthNone)
		verifier, _ := auth.GenerateCodeVerifier()
		txnID, cookies := startAuthorizeForm(t, gwSrv.URL, cid, redirectURI, auth.CodeChallengeS256(verifier), "s-ssrf")

		req, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/authorize", strings.NewReader("txn="+txnID+"&instance_url="+evil.URL+"&decision=allow"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := newNoRedirectClient().Do(req)
		if err != nil {
			t.Fatalf("POST /authorize: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "rejected by gateway security policy") {
			t.Fatalf("SSRF discovery status=%d body=%s", resp.StatusCode, body)
		}
	})
}

func TestGatewayJSONRPCErrorDoesNotEvictHealthyRuntime(t *testing.T) {
	t.Parallel()
	polario := newMockPolarioInstance(t, "jsonrpc-err")
	gw, gwSrv := startTestGateway(t, func(baseURL string) Options {
		return Options{PublicURL: baseURL, Stderr: io.Discard}
	})

	tok := runBrowserOAuthFlow(t, gwSrv.URL, polario.server.URL, auth.TokenEndpointAuthNone)
	sess := connectTestMCPClient(t, gwSrv.URL+"/mcp", tok.AccessToken)

	grant, ok := gw.store.FindGrantByAccessToken(tok.AccessToken)
	if !ok {
		t.Fatal("expected grant in store")
	}

	gw.runtimeMu.Lock()
	rtBefore := gw.runtimes[grant.ID]
	gw.runtimeMu.Unlock()
	if rtBefore == nil {
		t.Fatal("expected cached runtime after connect")
	}

	// Trigger a normal JSON-RPC error (-32602 Invalid params) on an upstream tool.
	polario.setFailNextToolJSONRPC(true)
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_projects"})
	if err != nil {
		t.Fatalf("CallTool returned unexpected transport error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected IsError=true from JSON-RPC tool error, got %+v", res)
	}

	// Healthy runtime must NOT have been evicted or closed on a JSON-RPC error.
	gw.runtimeMu.Lock()
	rtAfterJSONRPC := gw.runtimes[grant.ID]
	gw.runtimeMu.Unlock()
	if rtAfterJSONRPC != rtBefore {
		t.Fatalf("expected healthy runtime to remain cached after JSON-RPC error (before=%p, after=%p)", rtBefore, rtAfterJSONRPC)
	}

	// A non-transient plain-text HTTP 404 calls c.fail(err) in the SDK and MUST evict so the next call recovers.
	polario.setFailMCPOnceStatus(http.StatusNotFound)
	res404, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_projects"})
	if err == nil && (res404 == nil || !res404.IsError) {
		t.Fatalf("expected CallTool to fail on upstream 404, got %+v", res404)
	}
	gw.runtimeMu.Lock()
	rtAfter404 := gw.runtimes[grant.ID]
	gw.runtimeMu.Unlock()
	if rtAfter404 != nil {
		t.Fatalf("expected broken runtime to be evicted after upstream plain-text 404")
	}

	resRecovered, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_projects"})
	if err != nil || resRecovered.IsError {
		t.Fatalf("expected recovery after eviction, err=%v res=%+v", err, resRecovered)
	}
}
