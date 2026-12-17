package auth

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// LoginSession represents an active two-phase OAuth 2.1 + PKCE login session.
// Callers can either block with Wait (used by CLI login) or return AuthorizationURL
// immediately to a chat user and complete via CompleteWithCallback or Wait once
// the user finishes SSO authentication.
type LoginSession struct {
	Discovery        DiscoveryResult
	ClientID         string
	AuthorizationURL string
	RedirectURI      string
	ExpiresAt        time.Time
	BrowserOpened    bool
	BrowserError     string

	httpClient   *http.Client
	codeVerifier string
	state        string

	ctx    context.Context
	cancel context.CancelFunc
	srv    *http.Server

	resultCh    chan callbackResult
	readyCh     chan struct{}
	deliverOnce sync.Once
	closeOnce   sync.Once

	exchangeMu sync.Mutex
	mu         sync.Mutex
	completed  bool
	token      TokenResult
	finalErr   error
}

// StartLogin initializes an OAuth 2.1 + PKCE S256 login session against a Polario
// instance (discovery, callback listener, dynamic client registration, and
// authorization URL generation) without blocking for the browser callback.
// Callers must ensure Close is called when finished.
func StartLogin(ctx context.Context, httpClient *http.Client, instanceURL string, opts LoginOptions) (*LoginSession, error) {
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
	callbackAddr := strings.TrimSpace(opts.CallbackAddr)
	if callbackAddr == "" {
		callbackAddr = "127.0.0.1:0"
	}

	loginCtx, cancel := context.WithTimeout(ctx, timeout)
	expiresAt := time.Now().Add(timeout)

	discovery, err := Discover(loginCtx, httpClient, instanceURL)
	if err != nil {
		cancel()
		return nil, err
	}

	codeVerifier, err := GenerateCodeVerifier()
	if err != nil {
		cancel()
		return nil, err
	}
	codeChallenge := CodeChallengeS256(codeVerifier)

	state, err := GenerateState()
	if err != nil {
		cancel()
		return nil, err
	}

	ln, err := net.Listen("tcp", callbackAddr)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("listen on callback address %q: %w", callbackAddr, err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		cancel()
		return nil, fmt.Errorf("unexpected listener address type %T", ln.Addr())
	}

	callbackPath := "/callback"
	redirectURI := strings.TrimSpace(opts.RedirectURI)
	if redirectURI == "" {
		redirectURI = fmt.Sprintf("http://127.0.0.1:%d%s", tcpAddr.Port, callbackPath)
	} else {
		parsedRedirect, parseErr := url.Parse(redirectURI)
		if parseErr != nil || (parsedRedirect.Scheme != "http" && parsedRedirect.Scheme != "https") || parsedRedirect.Host == "" {
			_ = ln.Close()
			cancel()
			return nil, fmt.Errorf("invalid redirect URI %q", redirectURI)
		}
		if parsedRedirect.Path != "" {
			callbackPath = parsedRedirect.Path
		}
	}

	session := &LoginSession{
		Discovery:    discovery,
		RedirectURI:  redirectURI,
		ExpiresAt:    expiresAt,
		httpClient:   httpClient,
		codeVerifier: codeVerifier,
		state:        state,
		ctx:          loginCtx,
		cancel:       cancel,
		resultCh:     make(chan callbackResult, 1),
		readyCh:      make(chan struct{}),
	}

	mux := http.NewServeMux()
	callbackHandler := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeCallbackHTML(w, http.StatusMethodNotAllowed, "Authentication Failed", "Method not allowed.")
			return
		}

		if _, ok, doneErr := session.completedResult(); ok {
			if doneErr != nil {
				writeCallbackHTML(w, http.StatusBadRequest, "Authentication Failed", doneErr.Error())
			} else {
				writeCallbackHTML(w, http.StatusOK, "Authentication Successful", "Authentication is already complete. You may close this window.")
			}
			return
		}

		code, cbErr := session.validateCallbackQuery(r.URL.Query(), true)
		if cbErr != nil {
			writeCallbackHTML(w, http.StatusBadRequest, "Authentication Failed", cbErr.Error())
			session.deliver(callbackResult{err: cbErr})
			return
		}

		// Perform the PKCE token exchange before reporting success to the browser
		// so failed exchanges do not display a misleading "Authentication Successful" page.
		// closeOnComplete is false here to avoid deadlocking http.Server.Shutdown inside
		// the active handler; Wait() / Close() shuts the listener down once it wakes up.
		if _, exErr := session.exchangeCode(session.ctx, code, false, true); exErr != nil {
			writeCallbackHTML(w, http.StatusBadGateway, "Authentication Failed", exErr.Error())
			session.deliver(callbackResult{err: exErr})
			return
		}

		writeCallbackHTML(w, http.StatusOK, "Authentication Successful", "You may close this window and return to Polario.")
		session.deliver(callbackResult{code: code})
	}
	mux.HandleFunc(callbackPath, callbackHandler)
	if callbackPath != "/callback" {
		mux.HandleFunc("/callback", callbackHandler)
	}

	session.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = session.srv.Serve(ln)
	}()

	clientID, err := RegisterClient(loginCtx, httpClient, discovery.RegistrationEndpoint, clientName, redirectURI, discovery.Scope)
	if err != nil {
		session.Close()
		return nil, err
	}
	session.ClientID = clientID

	authURL, err := BuildAuthorizeURL(discovery, clientID, redirectURI, codeChallenge, state)
	if err != nil {
		session.Close()
		return nil, err
	}
	session.AuthorizationURL = authURL

	if opts.OnAuthURL != nil {
		opts.OnAuthURL(authURL)
	}
	if !opts.NoBrowser {
		if err := OpenBrowser(authURL); err != nil {
			session.BrowserError = err.Error()
		} else {
			session.BrowserOpened = true
		}
	}

	return session, nil
}

func (s *LoginSession) deliver(res callbackResult) {
	s.deliverOnce.Do(func() {
		s.resultCh <- res
		close(s.readyCh)
	})
}

func (s *LoginSession) validateCallbackQuery(q url.Values, requireState bool) (string, error) {
	if errCode := q.Get("error"); errCode != "" {
		desc := q.Get("error_description")
		msg := errCode
		if desc != "" {
			msg = fmt.Sprintf("%s: %s", errCode, desc)
		}
		return "", fmt.Errorf("OAuth authorization error: %s", msg)
	}

	gotState := q.Get("state")
	if requireState || gotState != "" {
		if subtle.ConstantTimeCompare([]byte(gotState), []byte(s.state)) != 1 {
			return "", fmt.Errorf("OAuth callback state mismatch")
		}
	}

	if gotIss := q.Get("iss"); gotIss != "" && gotIss != s.Discovery.Issuer {
		return "", fmt.Errorf("OAuth callback issuer mismatch: got %q, want %q", gotIss, s.Discovery.Issuer)
	}

	code := strings.TrimSpace(q.Get("code"))
	if code == "" {
		return "", fmt.Errorf("OAuth callback missing authorization code")
	}

	return code, nil
}

// CallbackReady returns a channel that is closed once the local callback server
// receives an authorization response or error.
func (s *LoginSession) CallbackReady() <-chan struct{} {
	return s.readyCh
}

// Wait blocks until the loopback callback arrives, ctx is canceled, or the
// login session times out, then exchanges the authorization code for tokens.
func (s *LoginSession) Wait(ctx context.Context) (TokenResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	if tok, ok, err := s.completedResult(); ok {
		s.Close()
		return tok, err
	}

	var cb callbackResult
	select {
	case cb = <-s.resultCh:
	case <-ctx.Done():
		if tok, ok, err := s.completedResult(); ok {
			s.Close()
			return tok, err
		}
		return TokenResult{}, fmt.Errorf("waiting for OAuth callback: %w", ctx.Err())
	case <-s.ctx.Done():
		if tok, ok, err := s.completedResult(); ok {
			s.Close()
			return tok, err
		}
		return TokenResult{}, fmt.Errorf("waiting for OAuth callback: %w", s.ctx.Err())
	}

	if tok, ok, err := s.completedResult(); ok {
		s.Close()
		return tok, err
	}

	if cb.err != nil {
		return s.finish(TokenResult{}, cb.err, true)
	}

	return s.exchangeCode(ctx, cb.code, true, true)
}

// CompleteWithCallback completes the OAuth 2.1 login using either a full redirect
// callback URL (e.g. "http://127.0.0.1:12345/callback?code=...&state=...") or a
// raw authorization code pasted by the user.
func (s *LoginSession) CompleteWithCallback(ctx context.Context, callbackURLOrCode string) (TokenResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	if tok, ok, err := s.completedResult(); ok {
		s.Close()
		return tok, err
	}
	if err := s.ctx.Err(); err != nil {
		return TokenResult{}, fmt.Errorf("OAuth login session expired or canceled: %w", err)
	}

	trimmed := strings.TrimSpace(callbackURLOrCode)
	if trimmed == "" {
		return TokenResult{}, fmt.Errorf("callback URL or authorization code is required")
	}

	var (
		code string
		err  error
	)
	if strings.Contains(trimmed, "://") || strings.Contains(trimmed, "?") || strings.Contains(trimmed, "code=") || strings.Contains(trimmed, "error=") {
		rawQuery := trimmed
		if strings.Contains(trimmed, "://") || strings.Contains(trimmed, "?") {
			parsed, parseErr := url.Parse(trimmed)
			if parseErr != nil {
				return TokenResult{}, fmt.Errorf("parse OAuth callback URL: %w", parseErr)
			}
			rawQuery = parsed.RawQuery
		}
		q, parseErr := url.ParseQuery(rawQuery)
		if parseErr != nil {
			return TokenResult{}, fmt.Errorf("parse OAuth callback query: %w", parseErr)
		}
		code, err = s.validateCallbackQuery(q, true)
		if err != nil {
			return TokenResult{}, err
		}
	} else {
		code = trimmed
	}

	// On manual completion, keep the session alive if the token exchange fails
	// (e.g. typo in a pasted code) so the user can retry without restarting OAuth.
	return s.exchangeCode(ctx, code, true, false)
}

func (s *LoginSession) completedResult() (TokenResult, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.completed {
		return TokenResult{}, false, nil
	}
	return s.token, true, s.finalErr
}

func (s *LoginSession) exchangeCode(ctx context.Context, code string, closeOnComplete, finalizeOnError bool) (TokenResult, error) {
	s.exchangeMu.Lock()
	defer s.exchangeMu.Unlock()

	if tok, ok, err := s.completedResult(); ok {
		if closeOnComplete {
			s.Close()
		}
		return tok, err
	}

	baseCtx := s.ctx
	if ctx != nil && ctx.Err() == nil {
		baseCtx = ctx
	}
	exchangeCtx, cancel := context.WithTimeout(baseCtx, defaultHTTPTimeout)
	defer cancel()

	tok, err := ExchangeCode(
		exchangeCtx,
		s.httpClient,
		s.Discovery.TokenEndpoint,
		s.ClientID,
		code,
		s.RedirectURI,
		s.codeVerifier,
		s.Discovery.Resource,
	)
	if err != nil && !finalizeOnError {
		return TokenResult{}, err
	}
	return s.finish(tok, err, closeOnComplete)
}

func (s *LoginSession) finish(tok TokenResult, err error, closeServer bool) (TokenResult, error) {
	s.mu.Lock()
	if !s.completed {
		s.completed = true
		s.token = tok
		s.finalErr = err
	}
	outTok, outErr := s.token, s.finalErr
	s.mu.Unlock()

	if closeServer {
		s.Close()
	}
	return outTok, outErr
}

// Close cancels the login session and shuts down the local callback HTTP server.
func (s *LoginSession) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		if s.srv != nil {
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer shutdownCancel()
			_ = s.srv.Shutdown(shutdownCtx)
		}
	})
}
