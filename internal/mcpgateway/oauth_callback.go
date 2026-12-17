package mcpgateway

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
)

func (g *Gateway) handleUpstreamCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	q := r.URL.Query()
	state := strings.TrimSpace(q.Get("state"))
	if state == "" {
		renderErrorPage(w, http.StatusBadRequest, "Missing OAuth State", "The callback from Polario did not include a valid state parameter. Please restart the login from your MCP client.")
		return
	}

	g.ephemeralMu.Lock()
	pending, ok := g.upstream[state]
	if ok {
		delete(g.upstream, state)
	}
	g.ephemeralMu.Unlock()

	if !ok || time.Now().After(pending.ExpiresAt) {
		renderErrorPage(w, http.StatusBadRequest, "Login Session Expired", "This Polario login session has expired or was already completed. Close this tab and restart the connection from your MCP client.")
		return
	}

	if errCode := strings.TrimSpace(q.Get("error")); errCode != "" {
		desc := strings.TrimSpace(q.Get("error_description"))
		if errCode == "invalid_client" {
			if delErr := g.store.DeleteUpstreamClient(pending.InstanceURL, g.CallbackURL()); delErr != nil {
				g.logger.Warn("evict upstream client failed", "instance_url", pending.InstanceURL, "err", delErr)
			}
		}
		g.redirectOAuthError(w, r, pending.DownstreamRedirect, pending.DownstreamState, errCode, desc)
		return
	}

	if gotIss := strings.TrimSpace(q.Get("iss")); gotIss != "" && gotIss != pending.Discovery.Issuer {
		g.redirectOAuthError(w, r, pending.DownstreamRedirect, pending.DownstreamState, "access_denied", "upstream issuer mismatch")
		return
	}

	upstreamCode := strings.TrimSpace(q.Get("code"))
	if upstreamCode == "" {
		g.redirectOAuthError(w, r, pending.DownstreamRedirect, pending.DownstreamState, "access_denied", "upstream callback missing authorization code")
		return
	}

	exCtx, cancel := context.WithTimeout(r.Context(), g.requestTimeout)
	defer cancel()

	tok, err := auth.ExchangeCode(
		exCtx,
		g.httpClient,
		pending.Discovery.TokenEndpoint,
		pending.UpstreamClientID,
		upstreamCode,
		g.CallbackURL(),
		pending.UpstreamCodeVerifier,
		pending.Discovery.Resource,
	)
	if err != nil {
		var oauthErr *auth.OAuthError
		if errors.As(err, &oauthErr) && oauthErr.Code == "invalid_client" {
			if delErr := g.store.DeleteUpstreamClient(pending.InstanceURL, g.CallbackURL()); delErr != nil {
				g.logger.Warn("evict upstream client failed", "instance_url", pending.InstanceURL, "err", delErr)
			}
		}
		g.logger.Warn("upstream code exchange failed", "instance_url", pending.InstanceURL, "err", err)
		g.redirectOAuthError(w, r, pending.DownstreamRedirect, pending.DownstreamState, "server_error", "upstream Polario token exchange failed")
		return
	}

	scope := strings.TrimSpace(tok.Scope)
	if scope == "" {
		scope = pending.Discovery.Scope
	}
	profile := config.Profile{
		AccessToken:           tok.AccessToken,
		AuthorizationEndpoint: pending.Discovery.AuthorizationEndpoint,
		ClientID:              pending.UpstreamClientID,
		ExpiresAt:             tok.ExpiresAt,
		InstanceURL:           pending.InstanceURL,
		Issuer:                pending.Discovery.Issuer,
		Name:                  config.DefaultProfileName(pending.InstanceURL),
		RefreshToken:          tok.RefreshToken,
		RegistrationEndpoint:  pending.Discovery.RegistrationEndpoint,
		Resource:              pending.Discovery.Resource,
		Scope:                 scope,
		TokenEndpoint:         pending.Discovery.TokenEndpoint,
	}

	downstreamCode, err := auth.RandomBase64URL(32)
	if err != nil {
		g.redirectOAuthError(w, r, pending.DownstreamRedirect, pending.DownstreamState, "server_error", "failed to issue authorization code")
		return
	}

	g.ephemeralMu.Lock()
	g.pruneExpiredLocked(time.Now())
	if pending.AuthTxnID != "" {
		delete(g.authTxns, pending.AuthTxnID)
	}
	if len(g.authCodes) >= maxPendingAuthEntries {
		g.ephemeralMu.Unlock()
		g.redirectOAuthError(w, r, pending.DownstreamRedirect, pending.DownstreamState, "temporarily_unavailable", "too many pending authorization codes")
		return
	}
	g.authCodes[downstreamCode] = pendingAuthCode{
		Code:                downstreamCode,
		DownstreamClientID:  pending.DownstreamClientID,
		DownstreamRedirect:  pending.DownstreamRedirect,
		DownstreamChallenge: pending.DownstreamChallenge,
		DownstreamScope:     pending.DownstreamScope,
		DownstreamResource:  pending.DownstreamResource,
		Upstream:            profile,
		ExpiresAt:           time.Now().Add(defaultAuthCodeTTL),
	}
	g.ephemeralMu.Unlock()

	cb, err := url.Parse(pending.DownstreamRedirect)
	if err != nil {
		renderErrorPage(w, http.StatusInternalServerError, "Redirect Error", "The registered MCP client redirect URI is invalid.")
		return
	}
	cbQ := cb.Query()
	cbQ.Set("code", downstreamCode)
	if pending.DownstreamState != "" {
		cbQ.Set("state", pending.DownstreamState)
	}
	cbQ.Set("iss", g.publicURL)
	cb.RawQuery = cbQ.Encode()

	http.Redirect(w, r, cb.String(), http.StatusFound)
}
