package mcpgateway

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
)

func (g *Gateway) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		g.handleAuthorizeGet(w, r)
	case http.MethodPost:
		g.handleAuthorizePost(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (g *Gateway) handleAuthorizeGet(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clientID := strings.TrimSpace(q.Get("client_id"))
	redirectURI := strings.TrimSpace(q.Get("redirect_uri"))

	client, ok := g.store.GetClient(clientID)
	if !ok {
		renderErrorPage(w, http.StatusBadRequest, "Invalid OAuth Client", "The provided client_id is not registered with this Polario MCP Gateway. Please restart the connection from your MCP client.")
		return
	}
	if redirectURI == "" || !matchesRegisteredRedirectURI(client.RedirectURIs, redirectURI) {
		renderErrorPage(w, http.StatusBadRequest, "Invalid Redirect URI", "The provided redirect_uri does not match the client registration.")
		return
	}

	state := q.Get("state")
	if q.Get("response_type") != "code" {
		g.redirectOAuthError(w, r, redirectURI, state, "unsupported_response_type", "response_type must be code")
		return
	}

	codeChallenge := strings.TrimSpace(q.Get("code_challenge"))
	codeChallengeMethod := strings.TrimSpace(q.Get("code_challenge_method"))
	if codeChallenge == "" || codeChallengeMethod != auth.CodeChallengeMethodS256 {
		g.redirectOAuthError(w, r, redirectURI, state, "invalid_request", "PKCE S256 code_challenge is required")
		return
	}

	resource := strings.TrimSpace(q.Get("resource"))
	if resource != "" && !g.isValidResource(resource) {
		g.redirectOAuthError(w, r, redirectURI, state, "invalid_target", "resource does not match this MCP gateway")
		return
	}
	if resource == "" {
		resource = g.MCPEndpointURL()
	}

	scope := strings.TrimSpace(q.Get("scope"))
	if scope == "" {
		scope = auth.ScopeMCPTools
	}
	if !slices.Contains(strings.Fields(scope), auth.ScopeMCPTools) {
		g.redirectOAuthError(w, r, redirectURI, state, "invalid_scope", "scope must include mcp:tools")
		return
	}

	txnID, err := auth.RandomBase64URL(32)
	if err != nil {
		g.redirectOAuthError(w, r, redirectURI, state, "server_error", "failed to create login transaction")
		return
	}
	csrfToken, err := auth.RandomBase64URL(32)
	if err != nil {
		g.redirectOAuthError(w, r, redirectURI, state, "server_error", "failed to create CSRF token")
		return
	}

	txn := pendingAuth{
		ID:            txnID,
		CSRFToken:     csrfToken,
		ClientID:      client.ClientID,
		ClientName:    client.ClientName,
		RedirectURI:   redirectURI,
		State:         state,
		CodeChallenge: codeChallenge,
		Scope:         scope,
		Resource:      resource,
		ExpiresAt:     time.Now().Add(defaultAuthTxnTTL),
	}

	g.ephemeralMu.Lock()
	g.pruneExpiredLocked(time.Now())
	if len(g.authTxns) >= maxPendingAuthEntries {
		g.ephemeralMu.Unlock()
		g.redirectOAuthError(w, r, redirectURI, state, "temporarily_unavailable", "too many pending authorization requests")
		return
	}
	g.authTxns[txnID] = txn
	g.ephemeralMu.Unlock()

	http.SetCookie(w, &http.Cookie{
		Name:     csrfCookieName,
		Value:    csrfToken,
		Path:     "/authorize",
		HttpOnly: true,
		Secure:   g.isHTTPS,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(defaultAuthTxnTTL.Seconds()),
	})

	prefill := strings.TrimSpace(q.Get("instance"))
	if prefill == "" {
		prefill = g.defaultInstance
	}

	renderAuthorizePage(w, http.StatusOK, authorizePageData{
		ClientName:  client.ClientName,
		TxnID:       txnID,
		InstanceURL: prefill,
		Suggestions: g.instanceSuggestions(),
		Restricted:  g.policy.Restricted(),
	})
}

func (g *Gateway) handleAuthorizePost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxOAuthBodyBytes)
	if err := r.ParseForm(); err != nil {
		renderErrorPage(w, http.StatusBadRequest, "Invalid Request", "Unable to read the submitted form data. Please restart the login from your MCP client.")
		return
	}

	txnID := strings.TrimSpace(r.PostForm.Get("txn"))
	g.ephemeralMu.Lock()
	txn, ok := g.authTxns[txnID]
	g.ephemeralMu.Unlock()
	if !ok || time.Now().After(txn.ExpiresAt) {
		g.deleteAuthTxn(txnID)
		renderErrorPage(w, http.StatusBadRequest, "Session Expired", "This login session has expired. Close this tab and restart the connection from your MCP client.")
		return
	}

	csrfCookie, err := r.Cookie(csrfCookieName)
	if err != nil || subtle.ConstantTimeCompare([]byte(csrfCookie.Value), []byte(txn.CSRFToken)) != 1 {
		renderErrorPage(w, http.StatusForbidden, "CSRF Check Failed", "Please open the login link directly from your MCP client and try again.")
		return
	}

	if strings.EqualFold(strings.TrimSpace(r.PostForm.Get("decision")), "deny") {
		g.deleteAuthTxn(txnID)
		g.redirectOAuthError(w, r, txn.RedirectURI, txn.State, "access_denied", "user canceled instance selection")
		return
	}

	rawInstance := strings.TrimSpace(r.PostForm.Get("instance_url"))
	renderRetry := func(msg string) {
		renderAuthorizePage(w, http.StatusBadRequest, authorizePageData{
			ClientName:   txn.ClientName,
			TxnID:        txn.ID,
			InstanceURL:  rawInstance,
			ErrorMessage: msg,
			Suggestions:  g.instanceSuggestions(),
			Restricted:   g.policy.Restricted(),
		})
	}

	normalizedURL, err := config.NormalizeInstanceURL(rawInstance)
	if err != nil {
		renderRetry("Please enter a valid Polario instance URL (for example, https://staging.polario.de).")
		return
	}
	if !g.policy.Allowed(normalizedURL) {
		renderRetry(fmt.Sprintf("Instance %s is not permitted by this gateway's policy.", normalizedURL))
		return
	}

	opCtx, cancel := context.WithTimeout(r.Context(), g.requestTimeout)
	defer cancel()

	discovery, err := auth.Discover(opCtx, g.httpClient, normalizedURL)
	if err != nil {
		if errors.Is(err, errUpstreamPolicyBlocked) {
			g.logger.Warn("upstream OAuth discovery rejected by policy", "instance_url", normalizedURL, "err", err)
			renderRetry(fmt.Sprintf("OAuth metadata returned by %s was rejected by gateway security policy.", normalizedURL))
			return
		}
		g.logger.Warn("upstream OAuth discovery failed", "instance_url", normalizedURL, "err", err)
		renderRetry(fmt.Sprintf("Could not discover OAuth metadata for %s. Verify the URL and ensure the Polario instance is reachable.", normalizedURL))
		return
	}
	if err := g.policy.ValidateDiscovery(discovery); err != nil {
		g.logger.Warn("upstream OAuth discovery rejected by policy", "instance_url", normalizedURL, "err", err)
		renderRetry(fmt.Sprintf("OAuth metadata returned by %s was rejected by gateway security policy.", normalizedURL))
		return
	}

	upstreamClientID, err := g.resolveUpstreamClientID(opCtx, normalizedURL, discovery)
	if err != nil {
		g.logger.Warn("upstream client registration failed", "instance_url", normalizedURL, "err", err)
		renderRetry(fmt.Sprintf("Could not register this gateway with %s. Please try again or contact your administrator.", normalizedURL))
		return
	}

	codeVerifier, err := auth.GenerateCodeVerifier()
	if err != nil {
		renderRetry("Internal error while generating PKCE verifier. Please try again.")
		return
	}
	upstreamState, err := auth.GenerateState()
	if err != nil {
		renderRetry("Internal error while generating OAuth state. Please try again.")
		return
	}

	authorizeURL, err := auth.BuildAuthorizeURL(discovery, upstreamClientID, g.CallbackURL(), auth.CodeChallengeS256(codeVerifier), upstreamState)
	if err != nil {
		g.logger.Warn("invalid upstream authorization URL", "instance_url", normalizedURL, "err", err)
		renderRetry(fmt.Sprintf("Instance %s returned an invalid authorization URL.", normalizedURL))
		return
	}

	g.ephemeralMu.Lock()
	g.pruneExpiredLocked(time.Now())
	if len(g.upstream) >= maxPendingAuthEntries {
		g.ephemeralMu.Unlock()
		renderRetry("Too many pending logins right now. Please try again shortly.")
		return
	}
	// Keep txnID valid until callback completion or TTL expiry so browser Back allows choosing another instance.
	g.upstream[upstreamState] = pendingUpstream{
		AuthTxnID:            txnID,
		UpstreamState:        upstreamState,
		DownstreamClientID:   txn.ClientID,
		DownstreamRedirect:   txn.RedirectURI,
		DownstreamState:      txn.State,
		DownstreamChallenge:  txn.CodeChallenge,
		DownstreamScope:      txn.Scope,
		DownstreamResource:   txn.Resource,
		InstanceURL:          normalizedURL,
		Discovery:            discovery,
		UpstreamClientID:     upstreamClientID,
		UpstreamCodeVerifier: codeVerifier,
		ExpiresAt:            time.Now().Add(defaultAuthTxnTTL),
	}
	g.ephemeralMu.Unlock()

	http.Redirect(w, r, authorizeURL, http.StatusFound)
}

func (g *Gateway) resolveUpstreamClientID(ctx context.Context, instanceURL string, discovery auth.DiscoveryResult) (string, error) {
	callbackURL := g.CallbackURL()
	if cached, ok := g.store.GetUpstreamClient(instanceURL, callbackURL, discovery.RegistrationEndpoint); ok && cached.ClientID != "" {
		return cached.ClientID, nil
	}

	key := upstreamClientKey(instanceURL, callbackURL)
	entry := g.acquireDCRLock(key)
	defer g.releaseDCRLock(key, entry)

	if cached, ok := g.store.GetUpstreamClient(instanceURL, callbackURL, discovery.RegistrationEndpoint); ok && cached.ClientID != "" {
		return cached.ClientID, nil
	}

	clientID, err := auth.RegisterClient(ctx, g.httpClient, discovery.RegistrationEndpoint, upstreamClientName, callbackURL, discovery.Scope)
	if err != nil {
		return "", err
	}
	if saveErr := g.store.SaveUpstreamClient(UpstreamClient{
		InstanceURL:          instanceURL,
		CallbackURL:          callbackURL,
		RegistrationEndpoint: discovery.RegistrationEndpoint,
		ClientID:             clientID,
		CreatedAt:            time.Now().Unix(),
	}); saveErr != nil {
		g.logger.Warn("save upstream client failed", "instance_url", instanceURL, "err", saveErr)
	}
	return clientID, nil
}

func (g *Gateway) acquireDCRLock(key string) *lockEntry {
	g.dcrMu.Lock()
	entry, ok := g.dcrLocks[key]
	if !ok {
		entry = &lockEntry{}
		g.dcrLocks[key] = entry
	}
	entry.refs++
	g.dcrMu.Unlock()
	entry.mu.Lock()
	return entry
}

func (g *Gateway) releaseDCRLock(key string, entry *lockEntry) {
	entry.mu.Unlock()
	g.dcrMu.Lock()
	entry.refs--
	if entry.refs == 0 && g.dcrLocks[key] == entry {
		delete(g.dcrLocks, key)
	}
	g.dcrMu.Unlock()
}

func (g *Gateway) instanceSuggestions() []string {
	seen := map[string]struct{}{}
	var out []string
	add := func(u string) {
		u = strings.TrimSpace(u)
		if u == "" || !g.policy.Allowed(u) {
			return
		}
		if _, ok := seen[u]; ok {
			return
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	add(g.defaultInstance)
	for _, s := range g.policy.Suggestions() {
		add(s)
	}
	return out
}

func (g *Gateway) deleteAuthTxn(txnID string) {
	if txnID == "" {
		return
	}
	g.ephemeralMu.Lock()
	delete(g.authTxns, txnID)
	g.ephemeralMu.Unlock()
}

func (g *Gateway) isValidResource(resource string) bool {
	trimmed := strings.TrimRight(strings.TrimSpace(resource), "/")
	return trimmed == g.MCPEndpointURL() || trimmed == g.publicURL
}

func (g *Gateway) redirectOAuthError(w http.ResponseWriter, r *http.Request, redirectURI, state, errCode, desc string) {
	u, err := url.Parse(redirectURI)
	if err != nil {
		renderErrorPage(w, http.StatusBadRequest, "OAuth Error", desc)
		return
	}
	q := u.Query()
	q.Set("error", errCode)
	if desc != "" {
		q.Set("error_description", desc)
	}
	if state != "" {
		q.Set("state", state)
	}
	q.Set("iss", g.publicURL)
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// matchesRegisteredRedirectURI performs exact redirect URI matching, with RFC 8252 §7.3
// port-agnostic matching for loopback HTTP URIs (127.0.0.1, ::1, localhost).
func matchesRegisteredRedirectURI(registered []string, candidate string) bool {
	if slices.Contains(registered, candidate) {
		return true
	}
	candURL, err := url.Parse(candidate)
	if err != nil || !isLoopbackHTTPURL(candURL) {
		return false
	}
	for _, raw := range registered {
		regURL, parseErr := url.Parse(raw)
		if parseErr != nil || !isLoopbackHTTPURL(regURL) {
			continue
		}
		if strings.EqualFold(regURL.Hostname(), candURL.Hostname()) &&
			regURL.Path == candURL.Path &&
			regURL.RawQuery == candURL.RawQuery {
			return true
		}
	}
	return false
}

func isLoopbackHTTPURL(u *url.URL) bool {
	if u == nil || !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "::1" || host == "localhost"
}
