package auth

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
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
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}

	clientName := opts.ClientName
	if clientName == "" {
		clientName = defaultClientName
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultLoginTimeout
	}

	loginCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	discovery, err := Discover(loginCtx, httpClient, instanceURL)
	if err != nil {
		return DiscoveryResult{}, "", TokenResult{}, err
	}

	codeVerifier, err := generateCodeVerifier()
	if err != nil {
		return DiscoveryResult{}, "", TokenResult{}, err
	}
	codeChallenge := codeChallengeS256(codeVerifier)

	state, err := generateState()
	if err != nil {
		return DiscoveryResult{}, "", TokenResult{}, err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return DiscoveryResult{}, "", TokenResult{}, fmt.Errorf("listen on loopback callback address: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return DiscoveryResult{}, "", TokenResult{}, fmt.Errorf("unexpected listener address type %T", ln.Addr())
	}
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d/callback", tcpAddr.Port)

	resultCh := make(chan callbackResult, 1)
	var deliverOnce sync.Once
	deliver := func(res callbackResult) {
		deliverOnce.Do(func() {
			resultCh <- res
		})
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeCallbackHTML(w, http.StatusMethodNotAllowed, "Authentication Failed", "Method not allowed.")
			return
		}

		q := r.URL.Query()
		if errCode := q.Get("error"); errCode != "" {
			desc := q.Get("error_description")
			msg := errCode
			if desc != "" {
				msg = fmt.Sprintf("%s: %s", errCode, desc)
			}
			writeCallbackHTML(w, http.StatusBadRequest, "Authentication Failed", msg)
			deliver(callbackResult{err: fmt.Errorf("OAuth authorization error: %s", msg)})
			return
		}

		gotState := q.Get("state")
		if subtle.ConstantTimeCompare([]byte(gotState), []byte(state)) != 1 {
			writeCallbackHTML(w, http.StatusBadRequest, "Authentication Failed", "Invalid state parameter.")
			deliver(callbackResult{err: fmt.Errorf("OAuth callback state mismatch")})
			return
		}

		if gotIss := q.Get("iss"); gotIss != "" && gotIss != discovery.Issuer {
			writeCallbackHTML(w, http.StatusBadRequest, "Authentication Failed", "Issuer mismatch.")
			deliver(callbackResult{err: fmt.Errorf("OAuth callback issuer mismatch: got %q, want %q", gotIss, discovery.Issuer)})
			return
		}

		code := q.Get("code")
		if code == "" {
			writeCallbackHTML(w, http.StatusBadRequest, "Authentication Failed", "Missing authorization code.")
			deliver(callbackResult{err: fmt.Errorf("OAuth callback missing authorization code")})
			return
		}

		writeCallbackHTML(w, http.StatusOK, "Authentication Successful", "You may close this window and return to the Polario CLI.")
		deliver(callbackResult{code: code})
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutdownCancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	clientID, err := registerClient(loginCtx, httpClient, discovery.RegistrationEndpoint, clientName, redirectURI, discovery.Scope)
	if err != nil {
		return DiscoveryResult{}, "", TokenResult{}, err
	}

	authURL, err := buildAuthorizeURL(discovery, clientID, redirectURI, codeChallenge, state)
	if err != nil {
		return DiscoveryResult{}, "", TokenResult{}, err
	}

	if opts.OnAuthURL != nil {
		opts.OnAuthURL(authURL)
	}
	if !opts.NoBrowser {
		if err := OpenBrowser(authURL); err != nil && opts.OnAuthURL == nil {
			return DiscoveryResult{}, "", TokenResult{}, fmt.Errorf("open browser: %w", err)
		}
	}

	var cb callbackResult
	select {
	case cb = <-resultCh:
		if cb.err != nil {
			return DiscoveryResult{}, "", TokenResult{}, cb.err
		}
	case <-loginCtx.Done():
		return DiscoveryResult{}, "", TokenResult{}, fmt.Errorf("waiting for OAuth callback: %w", loginCtx.Err())
	}

	form := url.Values{
		"grant_type":    {GrantTypeAuthorizationCode},
		"client_id":     {clientID},
		"code":          {cb.code},
		"redirect_uri":  {redirectURI},
		"code_verifier": {codeVerifier},
		"resource":      {discovery.Resource},
	}

	tokenRes, err := doTokenRequest(loginCtx, httpClient, discovery.TokenEndpoint, form, false)
	if err != nil {
		return DiscoveryResult{}, "", TokenResult{}, err
	}

	return discovery, clientID, tokenRes, nil
}

// Refresh exchanges a rotating refresh token for a new access and refresh token pair.
func Refresh(ctx context.Context, httpClient *http.Client, tokenEndpoint, clientID, resource, refreshToken string) (TokenResult, error) {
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
		"resource":      {resource},
		"scope":         {ScopeMCPTools},
	}

	return doTokenRequest(ctx, httpClient, tokenEndpoint, form, true)
}

func registerClient(ctx context.Context, httpClient *http.Client, registrationEndpoint, clientName, redirectURI, scope string) (string, error) {
	payload := dcrRequest{
		ApplicationType:         "native",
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

func buildAuthorizeURL(discovery DiscoveryResult, clientID, redirectURI, codeChallenge, state string) (string, error) {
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

		detail := oauthErr.Error
		if oauthErr.ErrorDescription != "" {
			if detail != "" {
				detail += ": " + oauthErr.ErrorDescription
			} else {
				detail = oauthErr.ErrorDescription
			}
		}

		expired := oauthErr.Error == "invalid_grant" ||
			(isRefresh && (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized))
		if expired {
			if detail != "" {
				return TokenResult{}, fmt.Errorf("token endpoint HTTP %d (%s): %w", resp.StatusCode, detail, ErrAuthExpired)
			}
			return TokenResult{}, fmt.Errorf("token endpoint HTTP %d: %w", resp.StatusCode, ErrAuthExpired)
		}

		if detail != "" {
			return TokenResult{}, fmt.Errorf("token endpoint HTTP %d: %s", resp.StatusCode, detail)
		}
		return TokenResult{}, fmt.Errorf("token endpoint HTTP %d", resp.StatusCode)
	}

	var tokResp tokenResponse
	if err := json.Unmarshal(body, &tokResp); err != nil {
		return TokenResult{}, fmt.Errorf("decode token response: %w", err)
	}
	if tokResp.AccessToken == "" {
		return TokenResult{}, fmt.Errorf("token response missing access_token")
	}

	return TokenResult{
		AccessToken:  tokResp.AccessToken,
		ExpiresAt:    time.Now().Unix() + tokResp.ExpiresIn,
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
