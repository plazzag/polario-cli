// Package mcpclient provides an auto-refreshing OAuth 2.1 transport and stateless
// Streamable HTTP MCP client for Polario instances.
package mcpclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
)

const (
	defaultHTTPTimeout    = 30 * time.Second
	refreshSkewSeconds    = 60
	maxErrorBodyDrainSize = 64 << 10
)

// TokenManager manages OAuth 2.1 access tokens and serializes rotating refresh
// token exchanges so a refresh token is never replayed concurrently.
type TokenManager struct {
	mu             sync.Mutex
	store          *config.Store
	onRefresh      func(config.Profile) error
	profile        config.Profile
	httpClient     *http.Client
	now            func() time.Time
	minProactiveAt int64
}

// NewTokenManager constructs a TokenManager for the given profile and config store.
func NewTokenManager(store *config.Store, profile config.Profile, httpClient *http.Client) *TokenManager {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}

	return &TokenManager{
		store:      store,
		profile:    profile,
		httpClient: httpClient,
		now:        time.Now,
	}
}

// NewTokenManagerWithCallback constructs a TokenManager that persists rotated
// tokens via onRefresh instead of a shared config.Store.
func NewTokenManagerWithCallback(profile config.Profile, httpClient *http.Client, onRefresh func(config.Profile) error) *TokenManager {
	tm := NewTokenManager(nil, profile, httpClient)
	tm.onRefresh = onRefresh
	return tm
}

// AccessToken returns a valid access token, proactively refreshing when within
// 60 seconds of expiry or when forceRefresh is true. Rotated tokens are persisted
// via onRefresh (if configured) or the config store before the mutex is released.
func (tm *TokenManager) AccessToken(ctx context.Context, forceRefresh bool) (string, error) {
	return tm.accessToken(ctx, forceRefresh, "")
}

// refreshAfter401 refreshes the access token only if no concurrent caller has
// already rotated past failedToken, preventing N parallel 401 responses from
// triggering N redundant rotating-refresh-token exchanges.
func (tm *TokenManager) refreshAfter401(ctx context.Context, failedToken string) (string, error) {
	return tm.accessToken(ctx, true, failedToken)
}

func (tm *TokenManager) canReuseAccessToken(now time.Time) bool {
	if tm.profile.AccessToken == "" {
		return false
	}
	// ExpiresAt <= 0 means the authorization server omitted expires_in; treat
	// the token as usable until a 401 response triggers refreshAfter401.
	if tm.profile.ExpiresAt <= 0 {
		return true
	}
	nowUnix := now.Unix()
	if nowUnix >= tm.profile.ExpiresAt {
		return false
	}
	// Without a refresh token we cannot proactively refresh, so keep using the
	// access token until it actually expires.
	if strings.TrimSpace(tm.profile.RefreshToken) == "" {
		return true
	}
	// Avoid refreshing on every request when the server issues a short-lived
	// access token (TTL <= refreshSkewSeconds).
	if tm.minProactiveAt > 0 && nowUnix < tm.minProactiveAt {
		return true
	}
	return nowUnix < tm.profile.ExpiresAt-refreshSkewSeconds
}

func (tm *TokenManager) accessToken(ctx context.Context, forceRefresh bool, failedToken string) (string, error) {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	nowFn := tm.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	if failedToken != "" && tm.profile.AccessToken != "" && tm.profile.AccessToken != failedToken && tm.canReuseAccessToken(now) {
		return tm.profile.AccessToken, nil
	}
	if !forceRefresh && tm.canReuseAccessToken(now) {
		return tm.profile.AccessToken, nil
	}

	if strings.TrimSpace(tm.profile.RefreshToken) == "" {
		return "", auth.ErrAuthExpired
	}

	tok, err := auth.Refresh(
		ctx,
		tm.httpClient,
		tm.profile.TokenEndpoint,
		tm.profile.ClientID,
		tm.profile.Resource,
		tm.profile.RefreshToken,
		tm.profile.Scope,
	)
	if err != nil {
		return "", err
	}

	updated := tm.profile
	updated.AccessToken = tok.AccessToken
	updated.ExpiresAt = tok.ExpiresAt
	if tok.Scope != "" {
		updated.Scope = tok.Scope
	}
	if tok.RefreshToken != "" {
		updated.RefreshToken = tok.RefreshToken
	}

	tm.profile = updated
	tm.minProactiveAt = 0
	if updated.ExpiresAt > 0 {
		if ttl := updated.ExpiresAt - nowFn().Unix(); ttl > 0 && ttl <= refreshSkewSeconds {
			half := ttl / 2
			if half < 1 {
				half = 1
			}
			tm.minProactiveAt = nowFn().Unix() + half
		}
	}

	if tm.onRefresh != nil {
		if err := tm.onRefresh(tm.profile); err != nil {
			return "", fmt.Errorf("persist refreshed tokens: %w", err)
		}
	} else if tm.store != nil {
		if err := tm.store.UpsertProfile(tm.profile, false); err != nil {
			return "", fmt.Errorf("persist refreshed tokens: %w", err)
		}
	}

	return tm.profile.AccessToken, nil
}

// Profile returns a thread-safe snapshot copy of the managed profile.
func (tm *TokenManager) Profile() config.Profile {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return tm.profile
}

type bearerRoundTripper struct {
	base   http.RoundTripper
	tokens *TokenManager
}

func newBearerRoundTripper(base http.RoundTripper, tokens *TokenManager) *bearerRoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &bearerRoundTripper{
		base:   base,
		tokens: tokens,
	}
}

func (rt *bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if rt.tokens == nil {
		return nil, errors.New("mcpclient: token manager is required")
	}

	base := rt.base
	if base == nil {
		base = http.DefaultTransport
	}

	var (
		bodyBytes []byte
		hasBody   bool
	)
	if req.Body != nil {
		var err error
		bodyBytes, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("buffer request body: %w", err)
		}
		hasBody = true
	}

	cloneWithToken := func(token string) *http.Request {
		clone := req.Clone(req.Context())
		if hasBody {
			clone.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			clone.ContentLength = int64(len(bodyBytes))
			clone.GetBody = func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(bodyBytes)), nil
			}
		}
		clone.Header.Set("Authorization", "Bearer "+token)
		return clone
	}

	token, err := rt.tokens.AccessToken(req.Context(), false)
	if err != nil {
		return nil, err
	}

	resp, err := base.RoundTrip(cloneWithToken(token))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodyDrainSize))
	_ = resp.Body.Close()

	newToken, err := rt.tokens.refreshAfter401(req.Context(), token)
	if err != nil {
		return nil, err
	}

	retryResp, err := base.RoundTrip(cloneWithToken(newToken))
	if err != nil {
		return nil, err
	}
	if retryResp.StatusCode == http.StatusUnauthorized {
		_, _ = io.Copy(io.Discard, io.LimitReader(retryResp.Body, maxErrorBodyDrainSize))
		_ = retryResp.Body.Close()
		return nil, fmt.Errorf("mcp request unauthorized after token refresh: %w", auth.ErrAuthExpired)
	}

	return retryResp, nil
}
