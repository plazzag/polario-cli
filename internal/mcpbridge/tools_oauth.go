package mcpbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
)

const (
	defaultCompleteWaitSeconds = 2
	maxCompleteWaitSeconds     = 30
)

func (b *Bridge) handleOAuthStart(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args struct {
		InstanceURL string `json:"instanceUrl"`
		Profile     string `json:"profile"`
		NoBrowser   bool   `json:"noBrowser"`
	}
	if len(req.Params.Arguments) > 0 {
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return errorToolResult(fmt.Sprintf("invalid arguments: %v", err)), nil
		}
	}

	b.mu.Lock()
	targetURL := b.targetURL
	targetProfile := b.targetProfile
	b.mu.Unlock()

	if rawURL := strings.TrimSpace(args.InstanceURL); rawURL != "" {
		normalizedURL, err := config.NormalizeInstanceURL(rawURL)
		if err != nil {
			return errorToolResult(fmt.Sprintf("invalid Polario environment URL %q: %v", rawURL, err)), nil
		}
		targetURL = normalizedURL
		if p := strings.TrimSpace(args.Profile); p != "" {
			targetProfile = p
		} else {
			targetProfile = config.DefaultProfileName(normalizedURL)
		}
		b.mu.Lock()
		b.targetURL = targetURL
		b.targetProfile = targetProfile
		b.mu.Unlock()
	} else if p := strings.TrimSpace(args.Profile); p != "" && targetURL != "" {
		targetProfile = p
		b.mu.Lock()
		b.targetProfile = targetProfile
		b.mu.Unlock()
	}

	if targetURL == "" {
		return errorToolResult("No Polario environment is defined yet. Ask the user for their Polario environment URL (e.g. https://meine-instanz.polario.de) and call polario_set_environment BEFORE starting OAuth2."), nil
	}
	if targetProfile == "" {
		targetProfile = config.DefaultProfileName(targetURL)
	}

	b.cancelPendingOAuth()
	b.disconnectUpstream(false)

	oauthCtx, cancel := context.WithTimeout(b.lifeCtx, b.loginTimeout)
	session, err := auth.StartLogin(oauthCtx, b.httpClient, targetURL, auth.LoginOptions{
		NoBrowser:    b.noBrowser || args.NoBrowser,
		Timeout:      b.loginTimeout,
		CallbackAddr: b.callbackAddr,
		RedirectURI:  b.redirectURI,
	})
	if err != nil {
		cancel()
		return errorToolResult(fmt.Sprintf("failed to start OAuth 2.1 login for %s: %v", targetURL, err)), nil
	}

	pending := &pendingOAuth{
		instanceURL: targetURL,
		profileName: targetProfile,
		session:     session,
		ctx:         oauthCtx,
		cancel:      cancel,
		doneCh:      make(chan struct{}),
	}

	b.mu.Lock()
	b.targetURL = targetURL
	b.targetProfile = targetProfile
	b.pending = pending
	b.mu.Unlock()

	go b.watchPendingLogin(pending)

	return jsonToolResult(map[string]any{
		"status":           "awaiting_user_login",
		"environment":      targetURL,
		"profile":          targetProfile,
		"authorizationUrl": session.AuthorizationURL,
		"redirectUri":      session.RedirectURI,
		"expiresAt":        session.ExpiresAt.UTC().Format(time.RFC3339),
		"browserOpened":    session.BrowserOpened,
		"nextAction":       "Display the clickable authorizationUrl to the user in the chat so they can sign in via Polario SSO. Once they confirm login, call polario_oauth_complete. If running in Docker or remotely where the localhost callback cannot reach this server, ask the user to copy and paste the full redirect URL from their browser's address bar and pass it as callbackUrl to polario_oauth_complete.",
	}), nil
}

func (b *Bridge) clearPendingIfCurrent(p *pendingOAuth) {
	b.mu.Lock()
	if b.pending == p {
		b.pending = nil
	}
	b.mu.Unlock()
}

func (b *Bridge) watchPendingLogin(p *pendingOAuth) {
	select {
	case <-p.session.CallbackReady():
		_, _ = b.finalizeLogin(p, "")
	case <-p.ctx.Done():
		p.session.Close()
		p.finalizeMu.Lock()
		alreadyFinalized := p.finalized
		p.finalizeMu.Unlock()
		if !alreadyFinalized {
			b.clearPendingIfCurrent(p)
		}
		p.markDone()
	}
}

func (b *Bridge) finalizeLogin(p *pendingOAuth, manualInput string) (config.Profile, error) {
	p.finalizeMu.Lock()
	defer p.finalizeMu.Unlock()

	if p.finalized {
		return p.resultProfile, p.resultErr
	}

	var (
		tok auth.TokenResult
		err error
	)
	trimmedManual := strings.TrimSpace(manualInput)
	if trimmedManual != "" {
		tok, err = p.session.CompleteWithCallback(p.ctx, trimmedManual)
		if err != nil {
			// Keep the pending session alive on recoverable manual input mistakes
			// (typos, state mismatch, malformed callbackUrl) unless the session itself expired.
			if p.ctx.Err() != nil || time.Now().After(p.session.ExpiresAt) {
				p.finalized = true
				p.resultErr = err
				b.clearPendingIfCurrent(p)
				p.cancel()
				p.markDone()
			}
			return config.Profile{}, err
		}
	} else {
		tok, err = p.session.Wait(p.ctx)
		if err != nil {
			p.finalized = true
			p.resultErr = err
			p.cancel()
			p.markDone()
			return config.Profile{}, err
		}
	}

	scope := strings.TrimSpace(tok.Scope)
	if scope == "" {
		scope = p.session.Discovery.Scope
	}

	profile := config.Profile{
		AccessToken:           tok.AccessToken,
		AuthorizationEndpoint: p.session.Discovery.AuthorizationEndpoint,
		ClientID:              p.session.ClientID,
		ExpiresAt:             tok.ExpiresAt,
		InstanceURL:           p.instanceURL,
		Issuer:                p.session.Discovery.Issuer,
		Name:                  p.profileName,
		RefreshToken:          tok.RefreshToken,
		RegistrationEndpoint:  p.session.Discovery.RegistrationEndpoint,
		Resource:              p.session.Discovery.Resource,
		Scope:                 scope,
		TokenEndpoint:         p.session.Discovery.TokenEndpoint,
	}

	if b.store != nil {
		if err := b.store.UpsertProfile(profile, true); err != nil {
			p.finalized = true
			p.resultErr = fmt.Errorf("save OAuth2 profile: %w", err)
			b.clearPendingIfCurrent(p)
			p.cancel()
			p.markDone()
			return config.Profile{}, p.resultErr
		}
	}

	b.mu.Lock()
	stillCurrent := b.pending == p
	b.mu.Unlock()
	if !stillCurrent {
		p.finalized = true
		p.resultProfile = profile
		p.cancel()
		p.markDone()
		return profile, nil
	}

	// Decouple upstream MCP initialization from per-request tool-call timeouts and
	// remaining login-link TTL once OAuth2 tokens have been issued.
	connectCtx, cancel := context.WithTimeout(b.lifeCtx, b.requestTimeout)
	defer cancel()

	if err := b.connectProfile(connectCtx, profile); err != nil {
		p.finalized = true
		p.resultErr = fmt.Errorf("OAuth2 login succeeded and credentials were saved, but MCP connection failed: %w", err)
		b.clearPendingIfCurrent(p)
		p.cancel()
		p.markDone()
		return config.Profile{}, p.resultErr
	}

	b.clearPendingIfCurrent(p)
	p.finalized = true
	p.resultProfile = profile
	p.cancel()
	p.markDone()
	return profile, nil
}

func (b *Bridge) handleOAuthComplete(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args struct {
		CallbackURL string `json:"callbackUrl"`
		Code        string `json:"code"`
		WaitSeconds *int   `json:"waitSeconds"`
	}
	if len(req.Params.Arguments) > 0 {
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return errorToolResult(fmt.Sprintf("invalid arguments: %v", err)), nil
		}
	}

	b.mu.Lock()
	pending := b.pending
	connected := b.connected
	targetURL := b.targetURL
	b.mu.Unlock()

	if pending == nil {
		if connected {
			return jsonToolResult(b.connectedSummary("OAuth 2.1 login is already complete and connected to Polario.")), nil
		}
		if targetURL == "" {
			return errorToolResult("No pending OAuth2 login and no Polario environment defined. Call polario_set_environment first, then polario_oauth_start."), nil
		}
		return errorToolResult(fmt.Sprintf("No pending OAuth2 login for %s. Call polario_oauth_start first.", targetURL)), nil
	}

	manualInput := strings.TrimSpace(args.CallbackURL)
	if manualInput == "" {
		manualInput = strings.TrimSpace(args.Code)
	}
	if manualInput != "" {
		errCh := make(chan error, 1)
		go func() {
			_, err := b.finalizeLogin(pending, manualInput)
			errCh <- err
		}()

		select {
		case err := <-errCh:
			if err != nil {
				pending.finalizeMu.Lock()
				finalized := pending.finalized
				pending.finalizeMu.Unlock()
				if finalized {
					b.clearPendingIfCurrent(pending)
					return errorToolResult(fmt.Sprintf("OAuth 2.1 completion failed: %v. Call polario_oauth_start to try again.", err)), nil
				}
				return errorToolResult(fmt.Sprintf("OAuth 2.1 completion failed (the login session is still active; you can retry polario_oauth_complete with the full callbackUrl): %v", err)), nil
			}
			return jsonToolResult(b.connectedSummary("OAuth 2.1 login completed and connected to Polario.")), nil
		case <-ctx.Done():
			return errorToolResult(fmt.Sprintf("OAuth 2.1 completion request canceled (%v). Call polario_status to verify whether the connection completed.", ctx.Err())), nil
		}
	}

	waitSec := defaultCompleteWaitSeconds
	if args.WaitSeconds != nil {
		waitSec = *args.WaitSeconds
		if waitSec < 0 {
			waitSec = 0
		}
		if waitSec > maxCompleteWaitSeconds {
			waitSec = maxCompleteWaitSeconds
		}
	}

	if waitSec > 0 {
		timer := time.NewTimer(time.Duration(waitSec) * time.Second)
		defer timer.Stop()
		select {
		case <-pending.doneCh:
		case <-timer.C:
		case <-ctx.Done():
			return errorToolResult(fmt.Sprintf("OAuth 2.1 completion canceled: %v", ctx.Err())), nil
		}
	}

	pending.finalizeMu.Lock()
	finalized := pending.finalized
	finalErr := pending.resultErr
	pending.finalizeMu.Unlock()

	if finalized {
		if finalErr != nil {
			b.mu.Lock()
			if b.pending == pending {
				b.pending = nil
			}
			b.mu.Unlock()
			return errorToolResult(fmt.Sprintf("OAuth 2.1 login failed: %v. Call polario_oauth_start to try again.", finalErr)), nil
		}
		return jsonToolResult(b.connectedSummary("OAuth 2.1 login completed automatically via browser callback and connected to Polario.")), nil
	}

	if time.Now().After(pending.session.ExpiresAt) {
		b.cancelPendingOAuth()
		return errorToolResult("The pending OAuth 2.1 login session expired. Call polario_oauth_start to generate a new login link."), nil
	}

	return jsonToolResult(map[string]any{
		"status":           "pending",
		"environment":      pending.instanceURL,
		"profile":          pending.profileName,
		"authorizationUrl": pending.session.AuthorizationURL,
		"redirectUri":      pending.session.RedirectURI,
		"expiresAt":        pending.session.ExpiresAt.UTC().Format(time.RFC3339),
		"nextAction":       "Still waiting for the user to complete Polario SSO login in their browser. If running in Docker or remotely where the localhost callback cannot reach this server, ask the user to copy and paste the full redirect URL from their browser's address bar and call polario_oauth_complete with callbackUrl.",
	}), nil
}
