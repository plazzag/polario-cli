package mcpgateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/plazzag/polario-cli/internal/auth"
)

const (
	maxRedirectURIsPerClient = 10
	maxRedirectURILength     = 2048
	maxClientNameLength      = 128
)

func (g *Gateway) handleAuthServerMetadata(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	authMethods := []string{auth.TokenEndpointAuthNone, auth.TokenEndpointAuthBasic, auth.TokenEndpointAuthPost}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                 g.publicURL,
		"authorization_endpoint": g.publicURL + "/authorize",
		"token_endpoint":         g.publicURL + "/token",
		"registration_endpoint":  g.publicURL + "/register",
		"revocation_endpoint":    g.publicURL + "/revoke",
		"revocation_endpoint_auth_methods_supported":     authMethods,
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{auth.GrantTypeAuthorizationCode, auth.GrantTypeRefreshToken},
		"code_challenge_methods_supported":               []string{auth.CodeChallengeMethodS256},
		"token_endpoint_auth_methods_supported":          authMethods,
		"scopes_supported":                               []string{auth.ScopeMCPTools},
		"authorization_response_iss_parameter_supported": true,
	})
}

func (g *Gateway) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		Scope                   string   `json:"scope"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxOAuthBodyBytes)).Decode(&req); err != nil {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_client_metadata", "invalid JSON payload")
		return
	}

	if len(req.RedirectURIs) == 0 {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uris must not be empty")
		return
	}
	if len(req.RedirectURIs) > maxRedirectURIsPerClient {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_redirect_uri", fmt.Sprintf("redirect_uris exceeds maximum (%d)", maxRedirectURIsPerClient))
		return
	}
	for _, uri := range req.RedirectURIs {
		if len(uri) > maxRedirectURILength || !isValidDownstreamRedirectURI(uri) {
			writeOAuthJSONError(w, http.StatusBadRequest, "invalid_redirect_uri", fmt.Sprintf("invalid redirect_uri %q", uri))
			return
		}
	}

	clientName := strings.TrimSpace(req.ClientName)
	if clientName == "" {
		clientName = "MCP Client"
	}
	if len(clientName) > maxClientNameLength {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_client_metadata", fmt.Sprintf("client_name exceeds maximum length (%d)", maxClientNameLength))
		return
	}

	authMethod := strings.TrimSpace(req.TokenEndpointAuthMethod)
	if authMethod == "" {
		authMethod = auth.TokenEndpointAuthNone
	}
	switch authMethod {
	case auth.TokenEndpointAuthNone, auth.TokenEndpointAuthBasic, auth.TokenEndpointAuthPost:
	default:
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_client_metadata", "unsupported token_endpoint_auth_method")
		return
	}

	grantTypes := req.GrantTypes
	if len(grantTypes) == 0 {
		grantTypes = []string{auth.GrantTypeAuthorizationCode, auth.GrantTypeRefreshToken}
	}
	if !slices.Contains(grantTypes, auth.GrantTypeAuthorizationCode) {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_client_metadata", "grant_types must include authorization_code")
		return
	}
	for _, gt := range grantTypes {
		if gt != auth.GrantTypeAuthorizationCode && gt != auth.GrantTypeRefreshToken {
			writeOAuthJSONError(w, http.StatusBadRequest, "invalid_client_metadata", fmt.Sprintf("unsupported grant_type %q", gt))
			return
		}
	}

	responseTypes := req.ResponseTypes
	if len(responseTypes) == 0 {
		responseTypes = []string{"code"}
	}
	if !slices.Contains(responseTypes, "code") {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_client_metadata", "response_types must include code")
		return
	}

	scope := strings.TrimSpace(req.Scope)
	if scope == "" {
		scope = auth.ScopeMCPTools
	}
	g.completeRegister(w, clientName, req.RedirectURIs, grantTypes, responseTypes, authMethod, scope)
}

func (g *Gateway) completeRegister(w http.ResponseWriter, clientName string, redirectURIs, grantTypes, responseTypes []string, authMethod, scope string) {
	rawID, err := auth.RandomBase64URL(24)
	if err != nil {
		writeOAuthJSONError(w, http.StatusInternalServerError, "server_error", "failed to generate client_id")
		return
	}
	clientID := "pmcp_cid_" + rawID

	var (
		clientSecret     string
		clientSecretHash string
	)
	if authMethod != auth.TokenEndpointAuthNone {
		rawSecret, secErr := auth.RandomBase64URL(32)
		if secErr != nil {
			writeOAuthJSONError(w, http.StatusInternalServerError, "server_error", "failed to generate client_secret")
			return
		}
		clientSecret = "pmcp_sec_" + rawSecret
		clientSecretHash = hashToken(clientSecret)
	}

	now := time.Now().Unix()
	client := DownstreamClient{
		ClientID:                clientID,
		ClientSecretHash:        clientSecretHash,
		ClientName:              clientName,
		RedirectURIs:            redirectURIs,
		GrantTypes:              grantTypes,
		ResponseTypes:           responseTypes,
		TokenEndpointAuthMethod: authMethod,
		Scope:                   scope,
		CreatedAt:               now,
	}
	if err := g.store.SaveClient(client); err != nil {
		if errors.Is(err, ErrTooManyClients) {
			g.logger.Warn("downstream client registration rejected: limit reached")
			writeOAuthJSONError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "maximum registered clients reached")
			return
		}
		g.logger.Error("save downstream client failed", "client_id", client.ClientID, "err", err)
		writeOAuthJSONError(w, http.StatusInternalServerError, "server_error", "failed to persist client registration")
		return
	}

	resp := map[string]any{
		"client_id":                  client.ClientID,
		"client_id_issued_at":        now,
		"client_name":                client.ClientName,
		"redirect_uris":              client.RedirectURIs,
		"grant_types":                client.GrantTypes,
		"response_types":             client.ResponseTypes,
		"token_endpoint_auth_method": client.TokenEndpointAuthMethod,
		"scope":                      client.Scope,
	}
	if clientSecret != "" {
		resp["client_secret"] = clientSecret
		resp["client_secret_expires_at"] = 0
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(resp)
}

// isValidDownstreamRedirectURI allows https://, loopback http://, and RFC 8252 native app custom URI schemes.
func isValidDownstreamRedirectURI(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Fragment != "" || parsed.User != nil {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	switch scheme {
	case "https":
		return parsed.Hostname() != ""
	case "http":
		host := strings.ToLower(parsed.Hostname())
		return host == "localhost" || host == "127.0.0.1" || host == "::1"
	case "javascript", "data", "vbscript", "file":
		return false
	default:
		return parsed.Host != "" || parsed.Path != ""
	}
}

func writeOAuthJSONError(w http.ResponseWriter, status int, errCode, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":             errCode,
		"error_description": desc,
	})
}
