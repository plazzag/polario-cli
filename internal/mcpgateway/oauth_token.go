package mcpgateway

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/plazzag/polario-cli/internal/auth"
)

func (g *Gateway) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxOAuthBodyBytes)
	if err := r.ParseForm(); err != nil {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_request", "invalid form payload")
		return
	}

	client, ok := g.authenticateDownstreamClient(w, r)
	if !ok {
		return
	}

	grantType := strings.TrimSpace(r.FormValue("grant_type"))
	if grantType == "" {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_request", "grant_type is required")
		return
	}
	switch grantType {
	case auth.GrantTypeAuthorizationCode, auth.GrantTypeRefreshToken:
	default:
		writeOAuthJSONError(w, http.StatusBadRequest, "unsupported_grant_type", "unsupported grant_type")
		return
	}
	if !slices.Contains(client.GrantTypes, grantType) {
		writeOAuthJSONError(w, http.StatusBadRequest, "unauthorized_client", "grant_type not allowed for client")
		return
	}

	switch grantType {
	case auth.GrantTypeAuthorizationCode:
		g.handleTokenAuthCode(w, r, client)
	case auth.GrantTypeRefreshToken:
		g.handleTokenRefresh(w, r, client)
	}
}

func (g *Gateway) handleTokenAuthCode(w http.ResponseWriter, r *http.Request, client DownstreamClient) {
	code := strings.TrimSpace(r.FormValue("code"))
	redirectURI := strings.TrimSpace(r.FormValue("redirect_uri"))
	codeVerifier := strings.TrimSpace(r.FormValue("code_verifier"))
	resource := strings.TrimSpace(r.FormValue("resource"))

	if code == "" || codeVerifier == "" {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_request", "code and code_verifier are required")
		return
	}

	g.ephemeralMu.Lock()
	entry, found := g.authCodes[code]
	if found {
		delete(g.authCodes, code)
	}
	g.ephemeralMu.Unlock()

	if !found || time.Now().After(entry.ExpiresAt) {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_grant", "invalid or expired authorization code")
		return
	}
	if entry.DownstreamClientID != client.ClientID {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_grant", "authorization code does not belong to this client")
		return
	}
	if redirectURI != entry.DownstreamRedirect {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_grant", "redirect_uri mismatch")
		return
	}
	if resource != "" && !g.isValidResource(resource) {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_target", "invalid resource")
		return
	}

	computedChallenge := auth.CodeChallengeS256(codeVerifier)
	if subtle.ConstantTimeCompare([]byte(computedChallenge), []byte(entry.DownstreamChallenge)) != 1 {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_grant", "PKCE verification failed")
		return
	}

	grantID, err := auth.RandomBase64URL(24)
	if err != nil {
		writeOAuthJSONError(w, http.StatusInternalServerError, "server_error", "failed to generate grant ID")
		return
	}
	accessRaw, err := auth.RandomBase64URL(32)
	if err != nil {
		writeOAuthJSONError(w, http.StatusInternalServerError, "server_error", "failed to generate access token")
		return
	}
	accessToken := "pmcp_at_" + accessRaw

	now := time.Now()
	accessExp := now.Add(g.accessTokenTTL)

	var (
		refreshToken     string
		refreshTokenHash string
		refreshExpUnix   int64
	)
	if slices.Contains(client.GrantTypes, auth.GrantTypeRefreshToken) {
		refreshRaw, rtErr := auth.RandomBase64URL(32)
		if rtErr != nil {
			writeOAuthJSONError(w, http.StatusInternalServerError, "server_error", "failed to generate refresh token")
			return
		}
		refreshToken = "pmcp_rt_" + refreshRaw
		refreshTokenHash = hashToken(refreshToken)
		refreshExpUnix = now.Add(g.refreshTokenTTL).Unix()
	}

	grant := Grant{
		ID:                 grantID,
		DownstreamClientID: client.ClientID,
		Scope:              entry.DownstreamScope,
		Resource:           entry.DownstreamResource,
		AccessTokenHash:    hashToken(accessToken),
		AccessExpiresAt:    accessExp.Unix(),
		RefreshTokenHash:   refreshTokenHash,
		RefreshExpiresAt:   refreshExpUnix,
		Upstream:           entry.Upstream,
		CreatedAt:          now.Unix(),
		UpdatedAt:          now.Unix(),
	}
	if err := g.store.SaveGrant(grant); err != nil {
		g.logger.Error("save grant failed", "grant_id", grant.ID, "client_id", client.ClientID, "err", err)
		writeOAuthJSONError(w, http.StatusInternalServerError, "server_error", "failed to persist session")
		return
	}

	writeTokenResponse(w, accessToken, int64(g.accessTokenTTL.Seconds()), refreshToken, grant.Scope)
}

func (g *Gateway) handleTokenRefresh(w http.ResponseWriter, r *http.Request, client DownstreamClient) {
	refreshToken := strings.TrimSpace(r.FormValue("refresh_token"))
	if refreshToken == "" {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_request", "refresh_token is required")
		return
	}

	grant, ok := g.store.FindGrantByRefreshToken(refreshToken)
	if !ok {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_grant", "invalid or expired refresh token")
		return
	}
	if grant.DownstreamClientID != client.ClientID {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_grant", "refresh token does not belong to this client")
		return
	}
	if grant.RefreshExpiresAt > 0 && time.Now().Unix() > grant.RefreshExpiresAt {
		if delErr := g.store.DeleteGrant(grant.ID); delErr != nil {
			g.logger.Warn("delete expired grant failed", "grant_id", grant.ID, "err", delErr)
		}
		g.evictGrantRuntime(grant.ID)
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_grant", "refresh token expired")
		return
	}

	newAccessRaw, err := auth.RandomBase64URL(32)
	if err != nil {
		writeOAuthJSONError(w, http.StatusInternalServerError, "server_error", "failed to generate access token")
		return
	}
	newRefreshRaw, err := auth.RandomBase64URL(32)
	if err != nil {
		writeOAuthJSONError(w, http.StatusInternalServerError, "server_error", "failed to generate refresh token")
		return
	}

	newAccess := "pmcp_at_" + newAccessRaw
	newRefresh := "pmcp_rt_" + newRefreshRaw
	now := time.Now()

	rotatedGrant, rotated, err := g.store.RotateGrantTokens(TokenRotation{
		GrantID:             grant.ID,
		ExpectedRefreshHash: hashToken(refreshToken),
		NewAccessHash:       hashToken(newAccess),
		NewAccessExpiresAt:  now.Add(g.accessTokenTTL).Unix(),
		NewRefreshHash:      hashToken(newRefresh),
		NewRefreshExpiresAt: now.Add(g.refreshTokenTTL).Unix(),
	})
	if err != nil {
		g.logger.Error("rotate grant tokens failed", "grant_id", grant.ID, "err", err)
		writeOAuthJSONError(w, http.StatusInternalServerError, "server_error", "failed to persist refreshed tokens")
		return
	}
	if !rotated {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_grant", "refresh token already used")
		return
	}

	writeTokenResponse(w, newAccess, int64(g.accessTokenTTL.Seconds()), newRefresh, rotatedGrant.Scope)
}

func (g *Gateway) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxOAuthBodyBytes)
	if err := r.ParseForm(); err != nil {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_request", "invalid form payload")
		return
	}

	// Authenticate client when credentials are supplied (RFC 7009 §2.1).
	var (
		authedClient  DownstreamClient
		hasClientAuth = r.Header.Get("Authorization") != "" ||
			strings.TrimSpace(r.FormValue("client_id")) != "" ||
			r.FormValue("client_secret") != ""
	)
	if hasClientAuth {
		var ok bool
		authedClient, ok = g.authenticateDownstreamClient(w, r)
		if !ok {
			return
		}
	}

	token := strings.TrimSpace(r.FormValue("token"))
	if token != "" {
		grant, found := g.store.FindGrantByToken(token)
		if found {
			owner, ownerExists := g.store.GetClient(grant.DownstreamClientID)
			isConfidential := ownerExists && owner.TokenEndpointAuthMethod != auth.TokenEndpointAuthNone
			if isConfidential && !hasClientAuth {
				if owner.TokenEndpointAuthMethod == auth.TokenEndpointAuthBasic {
					w.Header().Set("WWW-Authenticate", `Basic realm="polario-mcp-gateway"`)
				}
				writeOAuthJSONError(w, http.StatusUnauthorized, "invalid_client", "client authentication required to revoke token")
				return
			}
			if !hasClientAuth || authedClient.ClientID == grant.DownstreamClientID {
				expectedClientID := ""
				if hasClientAuth {
					expectedClientID = authedClient.ClientID
				}
				grantID, revoked, err := g.store.RevokeByTokenForClient(token, expectedClientID)
				if err != nil {
					g.logger.Error("revoke token persistence failed", "err", err)
					writeOAuthJSONError(w, http.StatusInternalServerError, "server_error", "failed to revoke token")
					return
				}
				if revoked {
					g.evictGrantRuntime(grantID)
				}
			}
		}
	}

	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

func writeTokenResponse(w http.ResponseWriter, accessToken string, expiresIn int64, refreshToken, scope string) {
	resp := map[string]any{
		"access_token": accessToken,
		"token_type":   "Bearer",
		"expires_in":   expiresIn,
		"scope":        scope,
	}
	if refreshToken != "" {
		resp["refresh_token"] = refreshToken
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}
