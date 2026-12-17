package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type callbackResult struct {
	code string
	err  error
}

// Login executes the full OAuth 2.1 + PKCE S256 browser login flow against a
// Polario instance, including discovery, dynamic client registration, loopback
// callback handling, and authorization code exchange.
func Login(ctx context.Context, httpClient *http.Client, instanceURL string, opts LoginOptions) (DiscoveryResult, string, TokenResult, error) {
	session, err := StartLogin(ctx, httpClient, instanceURL, opts)
	if err != nil {
		return DiscoveryResult{}, "", TokenResult{}, err
	}
	defer session.Close()

	if !opts.NoBrowser && opts.OnAuthURL == nil && session.BrowserError != "" {
		return DiscoveryResult{}, "", TokenResult{}, fmt.Errorf("open browser: %s", session.BrowserError)
	}

	tokenRes, err := session.Wait(ctx)
	if err != nil {
		return DiscoveryResult{}, "", TokenResult{}, err
	}

	return session.Discovery, session.ClientID, tokenRes, nil
}

// Refresh exchanges a rotating refresh token for a new access and refresh token pair.
func Refresh(ctx context.Context, httpClient *http.Client, tokenEndpoint, clientID, resource, refreshToken, scope string) (TokenResult, error) {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}
	if strings.TrimSpace(tokenEndpoint) == "" {
		return TokenResult{}, fmt.Errorf("token endpoint is required")
	}
	if strings.TrimSpace(clientID) == "" {
		return TokenResult{}, fmt.Errorf("client ID is required")
	}
	if strings.TrimSpace(refreshToken) == "" {
		return TokenResult{}, fmt.Errorf("missing refresh token: %w", ErrAuthExpired)
	}

	form := url.Values{
		"grant_type":    {GrantTypeRefreshToken},
		"client_id":     {clientID},
		"refresh_token": {refreshToken},
	}
	if res := strings.TrimSpace(resource); res != "" {
		form.Set("resource", res)
	}
	if sc := strings.TrimSpace(scope); sc != "" {
		form.Set("scope", sc)
	} else {
		form.Set("scope", ScopeMCPTools)
	}

	return doTokenRequest(ctx, httpClient, tokenEndpoint, form, true)
}

// ExchangeCode exchanges an OAuth 2.1 authorization code + PKCE verifier for access and refresh tokens.
func ExchangeCode(ctx context.Context, httpClient *http.Client, tokenEndpoint, clientID, code, redirectURI, codeVerifier, resource string) (TokenResult, error) {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}
	if strings.TrimSpace(tokenEndpoint) == "" {
		return TokenResult{}, fmt.Errorf("token endpoint is required")
	}
	if strings.TrimSpace(clientID) == "" {
		return TokenResult{}, fmt.Errorf("client ID is required")
	}
	if strings.TrimSpace(code) == "" {
		return TokenResult{}, fmt.Errorf("authorization code is required")
	}

	form := url.Values{
		"grant_type":    {GrantTypeAuthorizationCode},
		"client_id":     {clientID},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"code_verifier": {codeVerifier},
	}
	if res := strings.TrimSpace(resource); res != "" {
		form.Set("resource", res)
	}

	return doTokenRequest(ctx, httpClient, tokenEndpoint, form, false)
}

// RegisterClient performs RFC 7591 Dynamic Client Registration for a public OAuth 2.1 client.
func RegisterClient(ctx context.Context, httpClient *http.Client, registrationEndpoint, clientName, redirectURI, scope string) (string, error) {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}

	appType := "native"
	if parsed, err := url.Parse(redirectURI); err == nil && strings.EqualFold(parsed.Scheme, "https") {
		host := strings.ToLower(parsed.Hostname())
		if host != "localhost" && host != "127.0.0.1" && host != "::1" {
			appType = "web"
		}
	}

	payload := dcrRequest{
		ApplicationType:         appType,
		ClientName:              clientName,
		GrantTypes:              []string{GrantTypeAuthorizationCode, GrantTypeRefreshToken},
		RedirectURIs:            []string{redirectURI},
		ResponseTypes:           []string{"code"},
		Scope:                   scope,
		TokenEndpointAuthMethod: TokenEndpointAuthNone,
	}

	rawBody, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal dynamic client registration request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, registrationEndpoint, bytes.NewReader(rawBody))
	if err != nil {
		return "", fmt.Errorf("build dynamic client registration request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("dynamic client registration request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes))
	if err != nil {
		return "", fmt.Errorf("read dynamic client registration response: %w", err)
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("dynamic client registration failed with HTTP %d%s", resp.StatusCode, formatOAuthErrorSuffix(body))
	}

	var dcrResp dcrResponse
	if err := json.Unmarshal(body, &dcrResp); err != nil {
		return "", fmt.Errorf("decode dynamic client registration response: %w", err)
	}
	if dcrResp.ClientID == "" {
		return "", fmt.Errorf("dynamic client registration response missing client_id")
	}

	return dcrResp.ClientID, nil
}

// BuildAuthorizeURL constructs an OAuth 2.1 authorization request URL with PKCE S256 and RFC 8707 resource indicator.
func BuildAuthorizeURL(discovery DiscoveryResult, clientID, redirectURI, codeChallenge, state string) (string, error) {
	u, err := url.Parse(discovery.AuthorizationEndpoint)
	if err != nil {
		return "", fmt.Errorf("invalid authorization endpoint: %w", err)
	}

	q := u.Query()
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("scope", discovery.Scope)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", CodeChallengeMethodS256)
	q.Set("resource", discovery.Resource)
	q.Set("state", state)
	u.RawQuery = q.Encode()

	return u.String(), nil
}

func doTokenRequest(ctx context.Context, httpClient *http.Client, tokenEndpoint string, form url.Values, isRefresh bool) (TokenResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return TokenResult{}, fmt.Errorf("build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return TokenResult{}, fmt.Errorf("token request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes))
	if err != nil {
		return TokenResult{}, fmt.Errorf("read token response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		var oauthErr oauthErrorResponse
		_ = json.Unmarshal(body, &oauthErr)

		expired := oauthErr.Error == "invalid_grant" ||
			(isRefresh && (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized))
		var wrapped error
		if expired {
			wrapped = ErrAuthExpired
		}
		return TokenResult{}, &OAuthError{
			StatusCode:  resp.StatusCode,
			Code:        oauthErr.Error,
			Description: oauthErr.ErrorDescription,
			Err:         wrapped,
		}
	}

	var tokResp tokenResponse
	if err := json.Unmarshal(body, &tokResp); err != nil {
		return TokenResult{}, fmt.Errorf("decode token response: %w", err)
	}
	if tokResp.AccessToken == "" {
		return TokenResult{}, fmt.Errorf("token response missing access_token")
	}

	var expiresAt int64
	if tokResp.ExpiresIn > 0 {
		expiresAt = time.Now().Unix() + tokResp.ExpiresIn
	}

	return TokenResult{
		AccessToken:  tokResp.AccessToken,
		ExpiresAt:    expiresAt,
		RefreshToken: tokResp.RefreshToken,
		Scope:        tokResp.Scope,
	}, nil
}

func formatOAuthErrorSuffix(body []byte) string {
	var oauthErr oauthErrorResponse
	if err := json.Unmarshal(body, &oauthErr); err != nil || (oauthErr.Error == "" && oauthErr.ErrorDescription == "") {
		return ""
	}
	if oauthErr.Error != "" && oauthErr.ErrorDescription != "" {
		return fmt.Sprintf(" (%s: %s)", oauthErr.Error, oauthErr.ErrorDescription)
	}
	if oauthErr.Error != "" {
		return fmt.Sprintf(" (%s)", oauthErr.Error)
	}
	return fmt.Sprintf(" (%s)", oauthErr.ErrorDescription)
}

func writeCallbackHTML(w http.ResponseWriter, status int, title, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w,
		"<!doctype html><html><head><meta charset=\"utf-8\"><title>%s</title></head><body><h1>%s</h1><p>%s</p></body></html>",
		html.EscapeString(title),
		html.EscapeString(title),
		html.EscapeString(message),
	)
}
