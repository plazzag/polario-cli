package auth

import (
	"errors"
	"fmt"
	"time"
)

const (
	// ScopeMCPTools is the OAuth 2.1 scope required for Polario MCP tool access.
	ScopeMCPTools = "mcp:tools"
	// GrantTypeAuthorizationCode is the OAuth 2.1 authorization code grant type.
	GrantTypeAuthorizationCode = "authorization_code"
	// GrantTypeRefreshToken is the OAuth 2.1 refresh token grant type.
	GrantTypeRefreshToken = "refresh_token"
	// CodeChallengeMethodS256 is the RFC 7636 SHA-256 PKCE code challenge method.
	CodeChallengeMethodS256 = "S256"
	// TokenEndpointAuthNone indicates a public client without a client secret.
	TokenEndpointAuthNone = "none"
	// TokenEndpointAuthBasic indicates HTTP Basic client_secret authentication.
	TokenEndpointAuthBasic = "client_secret_basic"
	// TokenEndpointAuthPost indicates form-body client_secret authentication.
	TokenEndpointAuthPost = "client_secret_post"

	defaultClientName    = "Polario CLI"
	defaultLoginTimeout  = 5 * time.Minute
	defaultHTTPTimeout   = 30 * time.Second
	maxResponseBodyBytes = 1 << 20
)

// ErrAuthExpired indicates that credentials or refresh tokens are no longer valid
// and interactive re-authentication is required.
var ErrAuthExpired = errors.New("authentication expired")

// OAuthError represents a structured OAuth 2.1 error response returned by an
// authorization server's token endpoint.
type OAuthError struct {
	StatusCode  int
	Code        string
	Description string
	Err         error
}

func (e *OAuthError) Error() string {
	detail := e.Code
	if e.Description != "" {
		if detail != "" {
			detail += ": " + e.Description
		} else {
			detail = e.Description
		}
	}
	if e.Err != nil {
		if detail != "" {
			return fmt.Sprintf("token endpoint HTTP %d (%s): %v", e.StatusCode, detail, e.Err)
		}
		return fmt.Sprintf("token endpoint HTTP %d: %v", e.StatusCode, e.Err)
	}
	if detail != "" {
		return fmt.Sprintf("token endpoint HTTP %d: %s", e.StatusCode, detail)
	}
	return fmt.Sprintf("token endpoint HTTP %d", e.StatusCode)
}

func (e *OAuthError) Unwrap() error {
	return e.Err
}

// DiscoveryResult holds the discovered OAuth 2.1 endpoints and metadata for a Polario instance.
type DiscoveryResult struct {
	AuthorizationEndpoint string
	Issuer                string
	RegistrationEndpoint  string
	Resource              string
	Scope                 string
	TokenEndpoint         string
}

// LoginOptions configures the interactive OAuth 2.1 browser login flow.
type LoginOptions struct {
	ClientName   string // default: "Polario CLI"
	NoBrowser    bool
	OnAuthURL    func(string)
	Timeout      time.Duration // default: 5 * time.Minute
	CallbackAddr string        // default: "127.0.0.1:0"
	RedirectURI  string        // default: "http://127.0.0.1:<port>/callback"
}

// TokenResult holds the OAuth 2.1 tokens returned from a token endpoint request.
type TokenResult struct {
	AccessToken  string
	ExpiresAt    int64
	RefreshToken string
	Scope        string
}

type protectedResourceMetadata struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

type authorizationServerMetadata struct {
	Issuer                        string   `json:"issuer"`
	AuthorizationEndpoint         string   `json:"authorization_endpoint"`
	TokenEndpoint                 string   `json:"token_endpoint"`
	RegistrationEndpoint          string   `json:"registration_endpoint"`
	CodeChallengeMethodsSupported []string `json:"code_challenge_methods_supported"`
	ScopesSupported               []string `json:"scopes_supported"`
}

type dcrRequest struct {
	ApplicationType         string   `json:"application_type"`
	ClientName              string   `json:"client_name"`
	GrantTypes              []string `json:"grant_types"`
	RedirectURIs            []string `json:"redirect_uris"`
	ResponseTypes           []string `json:"response_types"`
	Scope                   string   `json:"scope"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
}

type dcrResponse struct {
	ClientID string `json:"client_id"`
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
	TokenType    string `json:"token_type"`
}

type oauthErrorResponse struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}
