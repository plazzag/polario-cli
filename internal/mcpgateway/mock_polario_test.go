package mcpgateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/auth"
)

type mockPolarioInstance struct {
	name   string
	server *httptest.Server

	mu                        sync.Mutex
	dcrCalls                  int
	refreshCalls              int
	registeredClients         map[string]string
	issuedCodes               map[string]mockAuthCode
	validAccessTokens         map[string]bool
	validRefreshTokens        map[string]bool
	tokenVersion              int
	expireRefresh             bool
	failMCPOnce               bool
	failMCPStatus             int
	failNextToolJSONRPC       bool
	failNextCodeInvalidClient bool
}

type mockAuthCode struct {
	clientID      string
	redirectURI   string
	codeChallenge string
	resource      string
}

func newMockPolarioInstance(t *testing.T, name string) *mockPolarioInstance {
	t.Helper()

	m := &mockPolarioInstance{
		name:               name,
		registeredClients:  map[string]string{},
		issuedCodes:        map[string]mockAuthCode{},
		validAccessTokens:  map[string]bool{},
		validRefreshTokens: map[string]bool{},
		tokenVersion:       1,
	}

	mcpSrv := mcp.NewServer(
		&mcp.Implementation{Name: "polario-mock-" + name, Version: "1.0.0"},
		&mcp.ServerOptions{Instructions: "Upstream instructions for " + name},
	)
	mcpSrv.AddTool(&mcp.Tool{
		Name:        "list_projects",
		Description: "List Polario projects on " + name,
		InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		m.mu.Lock()
		failJSONRPC := m.failNextToolJSONRPC
		if failJSONRPC {
			m.failNextToolJSONRPC = false
		}
		m.mu.Unlock()
		if failJSONRPC {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid parameters"}
		}
		payload := map[string]any{"instance": name, "projects": []string{name + "-proj-1"}}
		raw, _ := json.Marshal(payload)
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: string(raw)}},
			StructuredContent: payload,
		}, nil
	})
	mcpSrv.AddResource(&mcp.Resource{
		URI:         "polario://skills/event-bootstrap",
		Name:        "event-bootstrap",
		MIMEType:    "text/markdown",
		Description: "Bootstrap guide for " + name,
	}, func(_ context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{URI: "polario://skills/event-bootstrap", MIMEType: "text/markdown", Text: "# Skill for " + name},
			},
		}, nil
	})
	mcpSrv.AddPrompt(&mcp.Prompt{
		Name:        "bootstrap_event",
		Description: "Render bootstrap prompt for " + name,
	}, func(_ context.Context, _ *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{
			Description: "Prompt for " + name,
			Messages: []*mcp.PromptMessage{
				{Role: "user", Content: &mcp.TextContent{Text: "Bootstrap on " + name}},
			},
		}, nil
	})

	streamable := mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server { return mcpSrv }, &mcp.StreamableHTTPOptions{
		Stateless: true,
	})

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource/api/mcp", m.handlePRM)
	mux.HandleFunc("/.well-known/oauth-authorization-server/auth/connect", m.handleASMeta)
	mux.HandleFunc("/auth/connect/register", m.handleDCR)
	mux.HandleFunc("/auth/connect/authorize", m.handleAuthorize)
	mux.HandleFunc("/auth/connect/token", m.handleToken)
	mux.HandleFunc("/api/mcp", func(w http.ResponseWriter, r *http.Request) {
		tok := ""
		if h := r.Header.Get("Authorization"); len(h) > 7 && h[:7] == "Bearer " {
			tok = h[7:]
		}
		m.mu.Lock()
		failOnce := m.failMCPOnce
		failStatus := m.failMCPStatus
		if failOnce {
			m.failMCPOnce = false
			m.failMCPStatus = 0
		}
		ok := m.validAccessTokens[tok]
		m.mu.Unlock()
		if failOnce {
			if failStatus == 0 {
				failStatus = http.StatusBadGateway
			}
			http.Error(w, "upstream transient failure", failStatus)
			return
		}
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		streamable.ServeHTTP(w, r)
	})

	m.server = httptest.NewServer(mux)
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockPolarioInstance) dcrCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dcrCalls
}

func (m *mockPolarioInstance) refreshCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.refreshCalls
}

func (m *mockPolarioInstance) invalidateAccessTokens() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.validAccessTokens = map[string]bool{}
}

func (m *mockPolarioInstance) setExpireRefresh(v bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireRefresh = v
}

func (m *mockPolarioInstance) setFailMCPOnce(v bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failMCPOnce = v
	m.failMCPStatus = http.StatusBadGateway
}

func (m *mockPolarioInstance) setFailMCPOnceStatus(status int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failMCPOnce = true
	m.failMCPStatus = status
}

func (m *mockPolarioInstance) setFailNextToolJSONRPC(v bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failNextToolJSONRPC = v
}

func (m *mockPolarioInstance) setFailNextCodeInvalidClient(v bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failNextCodeInvalidClient = v
}

func (m *mockPolarioInstance) handlePRM(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"resource":              m.server.URL + "/api/mcp",
		"authorization_servers": []string{m.server.URL + "/auth/connect"},
		"scopes_supported":      []string{auth.ScopeMCPTools},
	})
}

func (m *mockPolarioInstance) handleASMeta(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                           m.server.URL + "/auth/connect",
		"authorization_endpoint":           m.server.URL + "/auth/connect/authorize",
		"token_endpoint":                   m.server.URL + "/auth/connect/token",
		"registration_endpoint":            m.server.URL + "/auth/connect/register",
		"code_challenge_methods_supported": []string{auth.CodeChallengeMethodS256},
		"scopes_supported":                 []string{auth.ScopeMCPTools},
	})
}

func (m *mockPolarioInstance) handleDCR(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.RedirectURIs) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	m.dcrCalls++
	clientID := fmt.Sprintf("polario-%s-client-%d", m.name, m.dcrCalls)
	m.registeredClients[clientID] = req.RedirectURIs[0]
	m.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"client_id": clientID})
}

func (m *mockPolarioInstance) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clientID := q.Get("client_id")
	redirectURI := q.Get("redirect_uri")

	m.mu.Lock()
	wantRedirect, ok := m.registeredClients[clientID]
	if !ok || wantRedirect != redirectURI {
		m.mu.Unlock()
		http.Error(w, "invalid client or redirect_uri", http.StatusBadRequest)
		return
	}
	code := fmt.Sprintf("up-code-%s-%d", m.name, len(m.issuedCodes)+1)
	m.issuedCodes[code] = mockAuthCode{
		clientID:      clientID,
		redirectURI:   redirectURI,
		codeChallenge: q.Get("code_challenge"),
		resource:      q.Get("resource"),
	}
	m.mu.Unlock()

	cb, _ := url.Parse(redirectURI)
	cbQ := cb.Query()
	cbQ.Set("code", code)
	cbQ.Set("state", q.Get("state"))
	cbQ.Set("iss", m.server.URL+"/auth/connect")
	cb.RawQuery = cbQ.Encode()
	http.Redirect(w, r, cb.String(), http.StatusFound)
}

func (m *mockPolarioInstance) handleToken(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	m.mu.Lock()
	defer m.mu.Unlock()

	var accessToken, refreshToken string
	switch r.Form.Get("grant_type") {
	case auth.GrantTypeAuthorizationCode:
		if m.failNextCodeInvalidClient {
			m.failNextCodeInvalidClient = false
			writeOAuthJSONError(w, http.StatusUnauthorized, "invalid_client", "upstream client evicted")
			return
		}
		code := r.Form.Get("code")
		entry, ok := m.issuedCodes[code]
		if !ok {
			writeOAuthJSONError(w, http.StatusBadRequest, "invalid_grant", "unknown code")
			return
		}
		delete(m.issuedCodes, code)
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != entry.codeChallenge || r.Form.Get("redirect_uri") != entry.redirectURI {
			writeOAuthJSONError(w, http.StatusBadRequest, "invalid_grant", "pkce or redirect mismatch")
			return
		}
		m.tokenVersion++
		accessToken = fmt.Sprintf("up-at-%s-v%d", m.name, m.tokenVersion)
		refreshToken = fmt.Sprintf("up-rt-%s-v%d", m.name, m.tokenVersion)
		m.validAccessTokens[accessToken] = true
		m.validRefreshTokens[refreshToken] = true
	case auth.GrantTypeRefreshToken:
		m.refreshCalls++
		oldRT := r.Form.Get("refresh_token")
		if m.expireRefresh || !m.validRefreshTokens[oldRT] {
			writeOAuthJSONError(w, http.StatusBadRequest, "invalid_grant", "refresh token invalid")
			return
		}
		delete(m.validRefreshTokens, oldRT)
		m.tokenVersion++
		accessToken = fmt.Sprintf("up-at-%s-v%d", m.name, m.tokenVersion)
		refreshToken = fmt.Sprintf("up-rt-%s-v%d", m.name, m.tokenVersion)
		m.validAccessTokens[accessToken] = true
		m.validRefreshTokens[refreshToken] = true
	default:
		writeOAuthJSONError(w, http.StatusBadRequest, "unsupported_grant_type", "unsupported")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  accessToken,
		"expires_in":    900,
		"refresh_token": refreshToken,
		"scope":         auth.ScopeMCPTools,
		"token_type":    "Bearer",
	})
}
