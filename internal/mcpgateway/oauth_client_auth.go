package mcpgateway

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/plazzag/polario-cli/internal/auth"
)

func (g *Gateway) authenticateDownstreamClient(w http.ResponseWriter, r *http.Request) (DownstreamClient, bool) {
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	basicID, basicSecret, hasBasic := r.BasicAuth()
	clientSecret := r.FormValue("client_secret")
	formSecretPresent := clientSecret != ""

	if authHeader != "" && formSecretPresent {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_request", "multiple client authentication methods")
		return DownstreamClient{}, false
	}

	clientID := strings.TrimSpace(r.FormValue("client_id"))
	if hasBasic {
		if clientID != "" && clientID != basicID {
			writeOAuthJSONError(w, http.StatusBadRequest, "invalid_request", "client_id mismatch")
			return DownstreamClient{}, false
		}
		clientID = basicID
		clientSecret = basicSecret
	}

	client, ok := g.store.GetClient(clientID)
	if !ok {
		if hasBasic {
			w.Header().Set("WWW-Authenticate", `Basic realm="polario-mcp-gateway"`)
		}
		writeOAuthJSONError(w, http.StatusUnauthorized, "invalid_client", "unknown client_id")
		return DownstreamClient{}, false
	}

	switch client.TokenEndpointAuthMethod {
	case auth.TokenEndpointAuthNone:
		if hasBasic || formSecretPresent {
			writeOAuthJSONError(w, http.StatusUnauthorized, "invalid_client", "unexpected client secret for public client")
			return DownstreamClient{}, false
		}
	case auth.TokenEndpointAuthBasic:
		if !hasBasic || subtle.ConstantTimeCompare([]byte(hashToken(clientSecret)), []byte(client.ClientSecretHash)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="polario-mcp-gateway"`)
			writeOAuthJSONError(w, http.StatusUnauthorized, "invalid_client", "invalid client credentials")
			return DownstreamClient{}, false
		}
	case auth.TokenEndpointAuthPost:
		if hasBasic || !formSecretPresent || subtle.ConstantTimeCompare([]byte(hashToken(clientSecret)), []byte(client.ClientSecretHash)) != 1 {
			writeOAuthJSONError(w, http.StatusUnauthorized, "invalid_client", "invalid client credentials")
			return DownstreamClient{}, false
		}
	default:
		writeOAuthJSONError(w, http.StatusUnauthorized, "invalid_client", "unsupported client auth method")
		return DownstreamClient{}, false
	}

	return client, true
}
