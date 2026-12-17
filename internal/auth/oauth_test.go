package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockOAuthServer struct {
	server *httptest.Server

	mu                    sync.Mutex
	useFallbackDiscovery  bool
	omitS256              bool
	omitScope             bool
	registeredClientID    string
	registeredRedirectURI string
	registeredClientName  string
	expectedCode          string
	expectedChallenge     string
	validRefreshToken     string
	rotatedRefreshToken   string
	dcrStatus             int
}

func newMockOAuthServer(t *testing.T) *mockOAuthServer {
	t.Helper()
	m := &mockOAuthServer{
		registeredClientID:  "polario-cli-client-123",
		expectedCode:        "auth-code-xyz",
		validRefreshToken:   "refresh-token-v1",
		rotatedRefreshToken: "refresh-token-v2",
		dcrStatus:           http.StatusCreated,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource/api/mcp", m.handleProtectedResource)
	mux.HandleFunc("/.well-known/oauth-authorization-server/auth/connect", m.handleAuthServerPrimary)
	mux.HandleFunc("/auth/connect/.well-known/oauth-authorization-server", m.handleAuthServerFallback)
	mux.HandleFunc("/auth/connect/register", m.handleRegister)
	mux.HandleFunc("/auth/connect/token", m.handleToken)

	m.server = httptest.NewServer(mux)
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockOAuthServer) issuer() string {
	return m.server.URL + "/auth/connect"
}

func (m *mockOAuthServer) resource() string {
	return m.server.URL + "/api/mcp"
}

func (m *mockOAuthServer) setExpectedChallenge(ch string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expectedChallenge = ch
}

func (m *mockOAuthServer) handleProtectedResource(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"resource":              m.resource(),
		"authorization_servers": []string{m.issuer()},
		"scopes_supported":      []string{ScopeMCPTools},
	})
}

func (m *mockOAuthServer) handleAuthServerPrimary(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	useFallback := m.useFallbackDiscovery
	m.mu.Unlock()
	if useFallback {
		http.NotFound(w, r)
		return
	}
	m.writeAuthServerMetadata(w)
}

func (m *mockOAuthServer) handleAuthServerFallback(w http.ResponseWriter, _ *http.Request) {
	m.writeAuthServerMetadata(w)
}

func (m *mockOAuthServer) writeAuthServerMetadata(w http.ResponseWriter) {
	m.mu.Lock()
	omitS256 := m.omitS256
	omitScope := m.omitScope
	m.mu.Unlock()

	methods := []string{CodeChallengeMethodS256}
	if omitS256 {
		methods = []string{"plain"}
	}
	scopes := []string{ScopeMCPTools}
	if omitScope {
		scopes = []string{"openid"}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                           m.issuer(),
		"authorization_endpoint":           m.server.URL + "/auth/connect/authorize",
		"token_endpoint":                   m.server.URL + "/auth/connect/token",
		"registration_endpoint":            m.server.URL + "/auth/connect/register",
		"code_challenge_methods_supported": methods,
		"scopes_supported":                 scopes,
	})
}

func (m *mockOAuthServer) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req dcrRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.ApplicationType != "native" ||
		req.TokenEndpointAuthMethod != TokenEndpointAuthNone ||
		req.Scope != ScopeMCPTools ||
		len(req.RedirectURIs) != 1 ||
		!strings.HasPrefix(req.RedirectURIs[0], "http://127.0.0.1:") ||
		!strings.HasSuffix(req.RedirectURIs[0], "/callback") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(oauthErrorResponse{Error: "invalid_client_metadata"})
		return
	}

	m.mu.Lock()
	m.registeredRedirectURI = req.RedirectURIs[0]
	m.registeredClientName = req.ClientName
	clientID := m.registeredClientID
	status := m.dcrStatus
	m.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"client_id": clientID,
	})
}

func (m *mockOAuthServer) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	switch r.Form.Get("grant_type") {
	case GrantTypeAuthorizationCode:
		if r.Form.Get("client_id") != m.registeredClientID {
			writeTokenError(w, http.StatusBadRequest, "invalid_client", "unknown client_id")
			return
		}
		if r.Form.Get("code") != m.expectedCode {
			writeTokenError(w, http.StatusBadRequest, "invalid_grant", "unknown authorization code")
			return
		}
		if r.Form.Get("redirect_uri") != m.registeredRedirectURI {
			writeTokenError(w, http.StatusBadRequest, "invalid_grant", "redirect_uri mismatch")
			return
		}
		if r.Form.Get("resource") != m.resource() {
			writeTokenError(w, http.StatusBadRequest, "invalid_target", "resource mismatch")
			return
		}
		verifier := r.Form.Get("code_verifier")
		sum := sha256.Sum256([]byte(verifier))
		computedChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
		if computedChallenge != m.expectedChallenge {
			writeTokenError(w, http.StatusBadRequest, "invalid_grant", "PKCE verification failed")
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "access-token-initial",
			"expires_in":    900,
			"refresh_token": m.validRefreshToken,
			"scope":         ScopeMCPTools,
			"token_type":    "Bearer",
		})

	case GrantTypeRefreshToken:
		if r.Form.Get("client_id") != m.registeredClientID {
			writeTokenError(w, http.StatusBadRequest, "invalid_client", "unknown client_id")
			return
		}
		if r.Form.Get("resource") != m.resource() {
			writeTokenError(w, http.StatusBadRequest, "invalid_target", "resource mismatch")
			return
		}
		if r.Form.Get("scope") != ScopeMCPTools {
			writeTokenError(w, http.StatusBadRequest, "invalid_scope", "unexpected scope")
			return
		}
		if r.Form.Get("refresh_token") != m.validRefreshToken {
			writeTokenError(w, http.StatusBadRequest, "invalid_grant", "refresh token expired or replayed")
			return
		}

		m.validRefreshToken = m.rotatedRefreshToken
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "access-token-refreshed",
			"expires_in":    900,
			"refresh_token": m.rotatedRefreshToken,
			"scope":         ScopeMCPTools,
			"token_type":    "Bearer",
		})

	default:
		writeTokenError(w, http.StatusBadRequest, "unsupported_grant_type", r.Form.Get("grant_type"))
	}
}

func writeTokenError(w http.ResponseWriter, status int, errCode, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(oauthErrorResponse{
		Error:            errCode,
		ErrorDescription: desc,
	})
}

func TestDiscover(t *testing.T) {
	t.Parallel()

	t.Run("primary RFC 8414 path insertion", func(t *testing.T) {
		t.Parallel()
		mock := newMockOAuthServer(t)

		res, err := Discover(context.Background(), mock.server.Client(), mock.server.URL+"/")
		if err != nil {
			t.Fatalf("Discover() error = %v", err)
		}
		if res.Issuer != mock.issuer() {
			t.Errorf("Issuer = %q, want %q", res.Issuer, mock.issuer())
		}
		if res.Resource != mock.resource() {
			t.Errorf("Resource = %q, want %q", res.Resource, mock.resource())
		}
		if res.Scope != ScopeMCPTools {
			t.Errorf("Scope = %q, want %q", res.Scope, ScopeMCPTools)
		}
		if res.AuthorizationEndpoint != mock.server.URL+"/auth/connect/authorize" {
			t.Errorf("AuthorizationEndpoint = %q", res.AuthorizationEndpoint)
		}
		if res.TokenEndpoint != mock.server.URL+"/auth/connect/token" {
			t.Errorf("TokenEndpoint = %q", res.TokenEndpoint)
		}
		if res.RegistrationEndpoint != mock.server.URL+"/auth/connect/register" {
			t.Errorf("RegistrationEndpoint = %q", res.RegistrationEndpoint)
		}
	})

	t.Run("fallback authorization server discovery URL", func(t *testing.T) {
		t.Parallel()
		mock := newMockOAuthServer(t)
		mock.useFallbackDiscovery = true

		res, err := Discover(context.Background(), mock.server.Client(), mock.server.URL)
		if err != nil {
			t.Fatalf("Discover() fallback error = %v", err)
		}
		if res.Issuer != mock.issuer() {
			t.Errorf("Issuer = %q, want %q", res.Issuer, mock.issuer())
		}
	})

	t.Run("rejects missing S256 support", func(t *testing.T) {
		t.Parallel()
		mock := newMockOAuthServer(t)
		mock.omitS256 = true

		if _, err := Discover(context.Background(), mock.server.Client(), mock.server.URL); err == nil {
			t.Fatal("expected error when S256 is unsupported")
		}
	})

	t.Run("rejects missing mcp:tools scope", func(t *testing.T) {
		t.Parallel()
		mock := newMockOAuthServer(t)
		mock.omitScope = true

		if _, err := Discover(context.Background(), mock.server.Client(), mock.server.URL); err == nil {
			t.Fatal("expected error when mcp:tools scope is unsupported")
		}
	})
}

func TestLoginEndToEnd(t *testing.T) {
	t.Parallel()
	mock := newMockOAuthServer(t)

	callbackStatusCh := make(chan int, 1)
	callbackErrCh := make(chan error, 1)

	before := time.Now().Unix()
	discovery, clientID, tok, err := Login(context.Background(), mock.server.Client(), mock.server.URL, LoginOptions{
		NoBrowser: true,
		Timeout:   10 * time.Second,
		OnAuthURL: func(rawAuthURL string) {
			u, err := url.Parse(rawAuthURL)
			if err != nil {
				callbackErrCh <- err
				return
			}
			q := u.Query()
			if q.Get("response_type") != "code" ||
				q.Get("scope") != ScopeMCPTools ||
				q.Get("code_challenge_method") != CodeChallengeMethodS256 ||
				q.Get("resource") != mock.resource() ||
				q.Get("client_id") != mock.registeredClientID ||
				q.Get("code_challenge") == "" ||
				q.Get("state") == "" {
				callbackErrCh <- errors.New("authorize URL missing required OAuth 2.1 parameters")
				return
			}

			mock.setExpectedChallenge(q.Get("code_challenge"))

			cbURL, err := url.Parse(q.Get("redirect_uri"))
			if err != nil {
				callbackErrCh <- err
				return
			}
			cbQuery := cbURL.Query()
			cbQuery.Set("code", mock.expectedCode)
			cbQuery.Set("state", q.Get("state"))
			cbQuery.Set("iss", mock.issuer())
			cbURL.RawQuery = cbQuery.Encode()

			go func() {
				resp, err := http.Get(cbURL.String())
				if err != nil {
					callbackErrCh <- err
					return
				}
				defer func() { _ = resp.Body.Close() }()
				_, _ = io.ReadAll(resp.Body)
				callbackStatusCh <- resp.StatusCode
			}()
		},
	})
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}

	select {
	case err := <-callbackErrCh:
		t.Fatalf("callback helper error: %v", err)
	case status := <-callbackStatusCh:
		if status != http.StatusOK {
			t.Errorf("callback HTTP status = %d, want 200", status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for callback response status")
	}

	if discovery.Issuer != mock.issuer() {
		t.Errorf("discovery.Issuer = %q, want %q", discovery.Issuer, mock.issuer())
	}
	if clientID != mock.registeredClientID {
		t.Errorf("clientID = %q, want %q", clientID, mock.registeredClientID)
	}
	if tok.AccessToken != "access-token-initial" {
		t.Errorf("AccessToken = %q, want %q", tok.AccessToken, "access-token-initial")
	}
	if tok.RefreshToken != "refresh-token-v1" {
		t.Errorf("RefreshToken = %q, want %q", tok.RefreshToken, "refresh-token-v1")
	}
	if tok.Scope != ScopeMCPTools {
		t.Errorf("Scope = %q, want %q", tok.Scope, ScopeMCPTools)
	}
	if tok.ExpiresAt < before+890 || tok.ExpiresAt > time.Now().Unix()+910 {
		t.Errorf("ExpiresAt = %d, expected around %d", tok.ExpiresAt, before+900)
	}
	if mock.registeredClientName != defaultClientName {
		t.Errorf("registered client_name = %q, want %q", mock.registeredClientName, defaultClientName)
	}
}

func TestLoginStateMismatch(t *testing.T) {
	t.Parallel()
	mock := newMockOAuthServer(t)

	statusCh := make(chan int, 1)
	_, _, _, err := Login(context.Background(), mock.server.Client(), mock.server.URL, LoginOptions{
		NoBrowser: true,
		Timeout:   5 * time.Second,
		OnAuthURL: func(rawAuthURL string) {
			u, _ := url.Parse(rawAuthURL)
			cbURL, _ := url.Parse(u.Query().Get("redirect_uri"))
			q := cbURL.Query()
			q.Set("code", mock.expectedCode)
			q.Set("state", "wrong-state")
			q.Set("iss", mock.issuer())
			cbURL.RawQuery = q.Encode()

			go func() {
				resp, reqErr := http.Get(cbURL.String())
				if reqErr != nil {
					return
				}
				defer func() { _ = resp.Body.Close() }()
				_, _ = io.ReadAll(resp.Body)
				statusCh <- resp.StatusCode
			}()
		},
	})
	if err == nil || !strings.Contains(err.Error(), "state") {
		t.Fatalf("expected state mismatch error, got %v", err)
	}
	if status := <-statusCh; status != http.StatusBadRequest {
		t.Errorf("callback status = %d, want 400", status)
	}
}

func TestLoginIssuerMismatch(t *testing.T) {
	t.Parallel()
	mock := newMockOAuthServer(t)

	statusCh := make(chan int, 1)
	_, _, _, err := Login(context.Background(), mock.server.Client(), mock.server.URL, LoginOptions{
		NoBrowser: true,
		Timeout:   5 * time.Second,
		OnAuthURL: func(rawAuthURL string) {
			u, _ := url.Parse(rawAuthURL)
			cbURL, _ := url.Parse(u.Query().Get("redirect_uri"))
			q := cbURL.Query()
			q.Set("code", mock.expectedCode)
			q.Set("state", u.Query().Get("state"))
			q.Set("iss", "https://evil.example.com/auth/connect")
			cbURL.RawQuery = q.Encode()

			go func() {
				resp, reqErr := http.Get(cbURL.String())
				if reqErr != nil {
					return
				}
				defer func() { _ = resp.Body.Close() }()
				_, _ = io.ReadAll(resp.Body)
				statusCh <- resp.StatusCode
			}()
		},
	})
	if err == nil || !strings.Contains(err.Error(), "issuer") {
		t.Fatalf("expected issuer mismatch error, got %v", err)
	}
	if status := <-statusCh; status != http.StatusBadRequest {
		t.Errorf("callback status = %d, want 400", status)
	}
}

func TestLoginCallbackErrorEscapesHTML(t *testing.T) {
	t.Parallel()
	mock := newMockOAuthServer(t)

	bodyCh := make(chan string, 1)
	_, _, _, err := Login(context.Background(), mock.server.Client(), mock.server.URL, LoginOptions{
		NoBrowser: true,
		Timeout:   5 * time.Second,
		OnAuthURL: func(rawAuthURL string) {
			u, _ := url.Parse(rawAuthURL)
			cbURL, _ := url.Parse(u.Query().Get("redirect_uri"))
			q := cbURL.Query()
			q.Set("error", "access_denied")
			q.Set("error_description", "<script>alert(1)</script>")
			cbURL.RawQuery = q.Encode()

			go func() {
				resp, reqErr := http.Get(cbURL.String())
				if reqErr != nil {
					return
				}
				defer func() { _ = resp.Body.Close() }()
				raw, _ := io.ReadAll(resp.Body)
				bodyCh <- string(raw)
			}()
		},
	})
	if err == nil || !strings.Contains(err.Error(), "access_denied") {
		t.Fatalf("expected access_denied error, got %v", err)
	}
	body := <-bodyCh
	if strings.Contains(body, "<script>") {
		t.Errorf("callback HTML did not escape script tag: %s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Errorf("callback HTML missing escaped error description: %s", body)
	}
}

func TestRefreshRotationAndInvalidGrant(t *testing.T) {
	t.Parallel()
	mock := newMockOAuthServer(t)

	tokenEndpoint := mock.server.URL + "/auth/connect/token"

	rotated, err := Refresh(context.Background(), mock.server.Client(), tokenEndpoint, mock.registeredClientID, mock.resource(), "refresh-token-v1", ScopeMCPTools)
	if err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	if rotated.AccessToken != "access-token-refreshed" {
		t.Errorf("AccessToken = %q, want %q", rotated.AccessToken, "access-token-refreshed")
	}
	if rotated.RefreshToken != "refresh-token-v2" {
		t.Errorf("RefreshToken = %q, want %q", rotated.RefreshToken, "refresh-token-v2")
	}
	if rotated.Scope != ScopeMCPTools {
		t.Errorf("Scope = %q, want %q", rotated.Scope, ScopeMCPTools)
	}

	// Replaying the old refresh token returns invalid_grant -> ErrAuthExpired.
	_, err = Refresh(context.Background(), mock.server.Client(), tokenEndpoint, mock.registeredClientID, mock.resource(), "refresh-token-v1", ScopeMCPTools)
	if !errors.Is(err, ErrAuthExpired) {
		t.Fatalf("expected ErrAuthExpired on invalid_grant, got %v", err)
	}
}

func TestRefreshHTTP401WrapsErrAuthExpired(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)

	_, err := Refresh(context.Background(), srv.Client(), srv.URL, "client-1", "https://example.com/api/mcp", "tok-1", "")
	if !errors.Is(err, ErrAuthExpired) {
		t.Fatalf("expected ErrAuthExpired on HTTP 401 refresh, got %v", err)
	}
}

func TestOpenBrowserRejectsInvalidURLs(t *testing.T) {
	t.Parallel()
	invalid := []string{
		"",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"ftp://example.com/resource",
		"https://",
	}
	for _, raw := range invalid {
		if err := OpenBrowser(raw); err == nil {
			t.Errorf("OpenBrowser(%q) expected error, got nil", raw)
		}
	}
}

func TestPKCE(t *testing.T) {
	t.Parallel()

	verifier, err := GenerateCodeVerifier()
	if err != nil {
		t.Fatalf("GenerateCodeVerifier() error = %v", err)
	}
	if len(verifier) != 64 {
		t.Errorf("len(verifier) = %d, want 64", len(verifier))
	}

	// RFC 7636 Appendix B test vector.
	const rfcVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const rfcChallenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if got := CodeChallengeS256(rfcVerifier); got != rfcChallenge {
		t.Errorf("CodeChallengeS256() = %q, want %q", got, rfcChallenge)
	}
}

func TestRegisterClientApplicationType(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		redirectURI string
		wantAppType string
	}{
		{name: "loopback http", redirectURI: "http://127.0.0.1:8080/oauth/callback", wantAppType: "native"},
		{name: "loopback https", redirectURI: "https://localhost:8443/oauth/callback", wantAppType: "native"},
		{name: "public https web", redirectURI: "https://polario-mcp.example.com/oauth/callback", wantAppType: "web"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotReq dcrRequest
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(dcrResponse{ClientID: "cid-1"})
			}))
			t.Cleanup(srv.Close)

			cid, err := RegisterClient(context.Background(), srv.Client(), srv.URL, "Test Client", tc.redirectURI, ScopeMCPTools)
			if err != nil {
				t.Fatalf("RegisterClient() error = %v", err)
			}
			if cid != "cid-1" {
				t.Fatalf("clientID = %q, want cid-1", cid)
			}
			if gotReq.ApplicationType != tc.wantAppType {
				t.Errorf("application_type = %q, want %q", gotReq.ApplicationType, tc.wantAppType)
			}
		})
	}
}

func TestExchangeCodeReturnsTypedOAuthError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeTokenError(w, http.StatusUnauthorized, "invalid_client", "client unknown")
	}))
	t.Cleanup(srv.Close)

	_, err := ExchangeCode(context.Background(), srv.Client(), srv.URL, "cid", "code", "https://example.com/cb", "verifier", "https://example.com/api/mcp")
	var oauthErr *OAuthError
	if !errors.As(err, &oauthErr) {
		t.Fatalf("expected *OAuthError, got %T (%v)", err, err)
	}
	if oauthErr.Code != "invalid_client" || oauthErr.StatusCode != http.StatusUnauthorized {
		t.Errorf("unexpected OAuthError: %+v", oauthErr)
	}
}

func TestStartLoginAndCompleteWithCallbackURL(t *testing.T) {
	t.Parallel()
	mock := newMockOAuthServer(t)

	session, err := StartLogin(context.Background(), mock.server.Client(), mock.server.URL, LoginOptions{
		NoBrowser: true,
		Timeout:   10 * time.Second,
	})
	if err != nil {
		t.Fatalf("StartLogin() error = %v", err)
	}
	defer session.Close()

	u, err := url.Parse(session.AuthorizationURL)
	if err != nil {
		t.Fatalf("parse AuthorizationURL: %v", err)
	}
	q := u.Query()
	mock.setExpectedChallenge(q.Get("code_challenge"))

	// Reject state mismatch on pasted callback URL.
	badCB, _ := url.Parse(session.RedirectURI)
	badQ := badCB.Query()
	badQ.Set("code", mock.expectedCode)
	badQ.Set("state", "wrong-state")
	badQ.Set("iss", mock.issuer())
	badCB.RawQuery = badQ.Encode()
	if _, err := session.CompleteWithCallback(context.Background(), badCB.String()); err == nil || !strings.Contains(err.Error(), "state") {
		t.Fatalf("expected state mismatch error, got %v", err)
	}

	// Complete cleanly with valid pasted callback URL (Docker/remote fallback).
	goodCB, _ := url.Parse(session.RedirectURI)
	goodQ := goodCB.Query()
	goodQ.Set("code", mock.expectedCode)
	goodQ.Set("state", q.Get("state"))
	goodQ.Set("iss", mock.issuer())
	goodCB.RawQuery = goodQ.Encode()

	tok, err := session.CompleteWithCallback(context.Background(), goodCB.String())
	if err != nil {
		t.Fatalf("CompleteWithCallback() error = %v", err)
	}
	if tok.AccessToken != "access-token-initial" {
		t.Errorf("AccessToken = %q, want %q", tok.AccessToken, "access-token-initial")
	}

	// Subsequent Wait returns cached token without re-exchanging.
	tok2, err := session.Wait(context.Background())
	if err != nil {
		t.Fatalf("Wait() after CompleteWithCallback error = %v", err)
	}
	if tok2.AccessToken != tok.AccessToken {
		t.Errorf("cached AccessToken = %q, want %q", tok2.AccessToken, tok.AccessToken)
	}
}

func TestCompleteWithCallbackRetriesAfterBadCode(t *testing.T) {
	t.Parallel()
	mock := newMockOAuthServer(t)

	session, err := StartLogin(context.Background(), mock.server.Client(), mock.server.URL, LoginOptions{
		NoBrowser: true,
		Timeout:   10 * time.Second,
	})
	if err != nil {
		t.Fatalf("StartLogin() error = %v", err)
	}
	defer session.Close()

	u, err := url.Parse(session.AuthorizationURL)
	if err != nil {
		t.Fatalf("parse AuthorizationURL: %v", err)
	}
	q := u.Query()
	mock.setExpectedChallenge(q.Get("code_challenge"))

	// Typo in pasted raw code returns invalid_grant without killing the session.
	if _, err := session.CompleteWithCallback(context.Background(), "typo-code"); err == nil {
		t.Fatal("expected error for typo raw code, got nil")
	}

	// Retrying with the valid pasted callback URL must still succeed.
	goodCB, _ := url.Parse(session.RedirectURI)
	goodQ := goodCB.Query()
	goodQ.Set("code", mock.expectedCode)
	goodQ.Set("state", q.Get("state"))
	goodQ.Set("iss", mock.issuer())
	goodCB.RawQuery = goodQ.Encode()

	tok, err := session.CompleteWithCallback(context.Background(), goodCB.String())
	if err != nil {
		t.Fatalf("retry CompleteWithCallback() error = %v", err)
	}
	if tok.AccessToken != "access-token-initial" {
		t.Errorf("AccessToken = %q, want %q", tok.AccessToken, "access-token-initial")
	}
}

func TestCallbackReturnsErrorHTMLWhenTokenExchangeFails(t *testing.T) {
	t.Parallel()
	mock := newMockOAuthServer(t)

	statusCh := make(chan int, 1)
	bodyCh := make(chan string, 1)

	_, _, _, err := Login(context.Background(), mock.server.Client(), mock.server.URL, LoginOptions{
		NoBrowser: true,
		Timeout:   5 * time.Second,
		OnAuthURL: func(rawAuthURL string) {
			u, _ := url.Parse(rawAuthURL)
			// Intentionally do NOT set expectedChallenge so /token rejects with invalid_grant.
			cbURL, _ := url.Parse(u.Query().Get("redirect_uri"))
			q := cbURL.Query()
			q.Set("code", mock.expectedCode)
			q.Set("state", u.Query().Get("state"))
			q.Set("iss", mock.issuer())
			cbURL.RawQuery = q.Encode()

			go func() {
				resp, reqErr := http.Get(cbURL.String())
				if reqErr != nil {
					return
				}
				defer func() { _ = resp.Body.Close() }()
				raw, _ := io.ReadAll(resp.Body)
				statusCh <- resp.StatusCode
				bodyCh <- string(raw)
			}()
		},
	})
	if err == nil {
		t.Fatal("expected token exchange failure, got nil")
	}
	if status := <-statusCh; status != http.StatusBadGateway {
		t.Errorf("callback HTTP status = %d, want 502", status)
	}
	body := <-bodyCh
	if !strings.Contains(body, "Authentication Failed") || strings.Contains(body, "Authentication Successful") {
		t.Errorf("callback HTML should report failure, got: %s", body)
	}
}

func TestRefreshAndExchangeOmitEmptyResourceAndPreserveScope(t *testing.T) {
	t.Parallel()

	var (
		mu              sync.Mutex
		seenRefreshForm url.Values
		seenCodeForm    url.Values
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		switch r.Form.Get("grant_type") {
		case GrantTypeRefreshToken:
			seenRefreshForm = r.Form
		case GrantTypeAuthorizationCode:
			seenCodeForm = r.Form
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		// Omit expires_in to verify ExpiresAt stays 0 instead of time.Now().Unix().
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "tok-no-expiry",
			"scope":        "mcp:tools custom:read",
			"token_type":   "Bearer",
		})
	}))
	t.Cleanup(srv.Close)

	tok, err := Refresh(context.Background(), srv.Client(), srv.URL, "cid", "", "rt-1", "mcp:tools custom:read")
	if err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	if tok.ExpiresAt != 0 {
		t.Errorf("ExpiresAt = %d, want 0 when expires_in is omitted", tok.ExpiresAt)
	}
	if _, hasResource := seenRefreshForm["resource"]; hasResource {
		t.Errorf("Refresh sent empty resource param: %v", seenRefreshForm)
	}
	if got := seenRefreshForm.Get("scope"); got != "mcp:tools custom:read" {
		t.Errorf("Refresh scope = %q, want %q", got, "mcp:tools custom:read")
	}

	tok2, err := ExchangeCode(context.Background(), srv.Client(), srv.URL, "cid", "code-1", "http://127.0.0.1/cb", "ver", "")
	if err != nil {
		t.Fatalf("ExchangeCode() error = %v", err)
	}
	if tok2.ExpiresAt != 0 {
		t.Errorf("ExchangeCode ExpiresAt = %d, want 0 when expires_in is omitted", tok2.ExpiresAt)
	}
	if _, hasResource := seenCodeForm["resource"]; hasResource {
		t.Errorf("ExchangeCode sent empty resource param: %v", seenCodeForm)
	}
}
