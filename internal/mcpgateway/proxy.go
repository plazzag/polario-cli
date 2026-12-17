package mcpgateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
	"github.com/plazzag/polario-cli/internal/mcpclient"
	"github.com/plazzag/polario-cli/internal/version"
)

type runtimeCtxKey struct{}

const toolConnectionInfo = "polario_connection_info"

type grantRuntime struct {
	grantID     string
	instanceURL string
	client      *mcpclient.Client
	server      *mcp.Server

	mu       sync.Mutex
	lastUsed time.Time
	closed   bool
}

func (rt *grantRuntime) touch() {
	rt.mu.Lock()
	rt.lastUsed = time.Now()
	rt.mu.Unlock()
}

func (rt *grantRuntime) idleSince() time.Time {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.lastUsed
}

func (rt *grantRuntime) close() {
	rt.mu.Lock()
	if rt.closed {
		rt.mu.Unlock()
		return
	}
	rt.closed = true
	client := rt.client
	rt.mu.Unlock()

	if client != nil {
		_ = client.Close()
	}
}

func (g *Gateway) verifyBearerToken(_ context.Context, token string, _ *http.Request) (*mcpauth.TokenInfo, error) {
	if strings.TrimSpace(token) == "" {
		return nil, mcpauth.ErrInvalidToken
	}
	grant, ok := g.store.FindGrantByAccessToken(token)
	if !ok {
		return nil, mcpauth.ErrInvalidToken
	}
	exp := time.Unix(grant.AccessExpiresAt, 0)
	if time.Now().After(exp) {
		return nil, mcpauth.ErrInvalidToken
	}
	scope := strings.TrimSpace(grant.Scope)
	if scope == "" {
		scope = auth.ScopeMCPTools
	}
	return &mcpauth.TokenInfo{
		UserID:     grant.ID,
		Scopes:     strings.Fields(scope),
		Expiration: exp,
		Extra: map[string]any{
			"grant_id":     grant.ID,
			"instance_url": grant.Upstream.InstanceURL,
		},
	}, nil
}

func (g *Gateway) serveMCP(w http.ResponseWriter, r *http.Request, streamable http.Handler) {
	info := mcpauth.TokenInfoFromContext(r.Context())
	if info == nil || strings.TrimSpace(info.UserID) == "" {
		g.writeUnauthorized(w, "invalid_token", "missing authenticated token")
		return
	}

	rt, err := g.ensureGrantRuntime(r.Context(), info.UserID)
	if err != nil {
		if errors.Is(err, auth.ErrAuthExpired) {
			if delErr := g.store.DeleteGrant(info.UserID); delErr != nil {
				g.logger.Warn("delete expired grant failed", "grant_id", info.UserID, "err", delErr)
			}
			g.evictGrantRuntime(info.UserID)
			g.writeUnauthorized(w, "invalid_token", "Polario session expired; please sign in again")
			return
		}
		g.logger.Warn("upstream MCP connect failed", "grant_id", info.UserID, "err", err)
		http.Error(w, "failed to connect to upstream Polario MCP server", http.StatusBadGateway)
		return
	}

	ctx := context.WithValue(r.Context(), runtimeCtxKey{}, rt)
	streamable.ServeHTTP(w, r.WithContext(ctx))
}

func (g *Gateway) serverForRequest(r *http.Request) *mcp.Server {
	rt, _ := r.Context().Value(runtimeCtxKey{}).(*grantRuntime)
	if rt == nil {
		return nil
	}
	return rt.server
}

func (g *Gateway) writeUnauthorized(w http.ResponseWriter, errCode, desc string) {
	headerVal := fmt.Sprintf("Bearer error=%q, error_description=%q, resource_metadata=%q", errCode, desc, g.resourceMetadataURL())
	w.Header().Set("WWW-Authenticate", headerVal)
	http.Error(w, desc, http.StatusUnauthorized)
}

func (g *Gateway) acquireGrantLock(grantID string) *lockEntry {
	g.runtimeMu.Lock()
	entry, ok := g.initLocks[grantID]
	if !ok {
		entry = &lockEntry{}
		g.initLocks[grantID] = entry
	}
	entry.refs++
	g.runtimeMu.Unlock()
	entry.mu.Lock()
	return entry
}

func (g *Gateway) releaseGrantLock(grantID string, entry *lockEntry) {
	entry.mu.Unlock()
	g.runtimeMu.Lock()
	entry.refs--
	if entry.refs == 0 && g.initLocks[grantID] == entry {
		delete(g.initLocks, grantID)
	}
	g.runtimeMu.Unlock()
}

func (g *Gateway) ensureGrantRuntime(ctx context.Context, grantID string) (*grantRuntime, error) {
	g.runtimeMu.Lock()
	if existing, ok := g.runtimes[grantID]; ok {
		g.runtimeMu.Unlock()
		return existing, nil
	}
	g.runtimeMu.Unlock()

	lock := g.acquireGrantLock(grantID)
	defer g.releaseGrantLock(grantID, lock)

	g.runtimeMu.Lock()
	if existing, ok := g.runtimes[grantID]; ok {
		g.runtimeMu.Unlock()
		return existing, nil
	}
	g.runtimeMu.Unlock()

	grant, ok := g.store.GetGrant(grantID)
	if !ok {
		return nil, auth.ErrAuthExpired
	}

	connectCtx, cancel := context.WithTimeout(ctx, g.requestTimeout)
	defer cancel()

	client, err := mcpclient.ConnectWithOptions(connectCtx, grant.Upstream, mcpclient.ConnectOptions{
		HTTPClient: g.httpClient,
		Timeout:    g.requestTimeout,
		OnRefresh: func(updated config.Profile) error {
			return g.store.UpdateGrantUpstream(grantID, updated)
		},
	})
	if err != nil {
		g.evictStaleUpstreamClientIfNeeded(grant.Upstream.InstanceURL, err)
		return nil, err
	}

	rt, err := g.buildGrantRuntime(connectCtx, grantID, grant.Upstream.InstanceURL, client)
	if err != nil {
		_ = client.Close()
		g.evictStaleUpstreamClientIfNeeded(grant.Upstream.InstanceURL, err)
		return nil, err
	}

	// Re-verify the grant was not revoked while we were connecting upstream.
	if _, stillValid := g.store.GetGrant(grantID); !stillValid {
		rt.close()
		return nil, auth.ErrAuthExpired
	}

	g.runtimeMu.Lock()
	displaced := g.runtimes[grantID]
	g.runtimes[grantID] = rt
	g.runtimeMu.Unlock()
	if displaced != nil && displaced != rt {
		displaced.close()
	}
	return rt, nil
}

func (g *Gateway) buildGrantRuntime(ctx context.Context, grantID, instanceURL string, client *mcpclient.Client) (*grantRuntime, error) {
	tools, err := client.ListTools(ctx)
	if err != nil {
		return nil, fmt.Errorf("list upstream tools: %w", err)
	}
	skills, skillsErr := client.ListSkills(ctx)
	if skillsErr != nil {
		g.logger.Warn("list upstream skills failed", "grant_id", grantID, "instance_url", instanceURL, "err", skillsErr)
	}
	prompts, promptsErr := client.ListPrompts(ctx)
	if promptsErr != nil {
		g.logger.Warn("list upstream prompts failed", "grant_id", grantID, "instance_url", instanceURL, "err", promptsErr)
	}

	instructions := fmt.Sprintf("Connected Polario instance: %s", instanceURL)
	if upstreamInst := strings.TrimSpace(client.Instructions()); upstreamInst != "" {
		instructions = instructions + "\n\n" + upstreamInst
	}

	server := mcp.NewServer(
		&mcp.Implementation{Name: "polario-mcp-gateway", Version: version.Version},
		&mcp.ServerOptions{
			Instructions: instructions,
			Logger:       g.logger,
		},
	)

	rt := &grantRuntime{
		grantID:     grantID,
		instanceURL: instanceURL,
		client:      client,
		server:      server,
		lastUsed:    time.Now(),
	}

	seenTools := map[string]struct{}{}
	for _, tool := range tools {
		if tool == nil || strings.TrimSpace(tool.Name) == "" {
			continue
		}
		sanitized := mcpclient.SanitizeTool(tool)
		toolName := sanitized.Name
		seenTools[toolName] = struct{}{}

		server.AddTool(sanitized, func(callCtx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args map[string]any
			if len(req.Params.Arguments) > 0 {
				if unmarshalErr := json.Unmarshal(req.Params.Arguments, &args); unmarshalErr != nil {
					return toolError(fmt.Sprintf("invalid JSON arguments for %q: %v", toolName, unmarshalErr)), nil
				}
			}
			if args == nil {
				args = map[string]any{}
			}
			tCtx, cancel := context.WithTimeout(callCtx, g.requestTimeout)
			defer cancel()

			res, callErr := client.CallTool(tCtx, toolName, args)
			if callErr != nil {
				if g.handleUpstreamCallError(grantID, instanceURL, "call_tool:"+toolName, callErr) {
					return toolError(fmt.Sprintf("Polario session expired for %s; reconnect to re-authenticate.", instanceURL)), nil
				}
				return toolError(fmt.Sprintf("upstream Polario tool %q failed: %v", toolName, callErr)), nil
			}
			rt.touch()
			return res, nil
		})
	}

	if _, collision := seenTools[toolConnectionInfo]; !collision {
		server.AddTool(&mcp.Tool{
			Name:        toolConnectionInfo,
			Description: "Return metadata about the currently authenticated Polario instance connected through the MCP gateway.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			rt.touch()
			profile := client.TokenManager().Profile()
			payload := map[string]any{
				"instanceUrl": instanceURL,
				"resource":    profile.Resource,
				"expiresAt":   formatUnixExpiry(profile.ExpiresAt),
			}
			if info := client.ServerInfo(); info != nil {
				payload["mcpServer"] = info.Name
				payload["mcpVersion"] = info.Version
			}
			raw, _ := json.MarshalIndent(payload, "", "  ")
			return &mcp.CallToolResult{
				Content:           []mcp.Content{&mcp.TextContent{Text: string(raw)}},
				StructuredContent: payload,
			}, nil
		})
	}

	for _, res := range skills {
		if res == nil || strings.TrimSpace(res.URI) == "" {
			continue
		}
		r := *res
		uri := r.URI
		mimeType := r.MIMEType
		server.AddResource(&r, func(callCtx context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			tCtx, cancel := context.WithTimeout(callCtx, g.requestTimeout)
			defer cancel()
			text, readErr := client.GetSkill(tCtx, uri)
			if readErr != nil {
				if g.handleUpstreamCallError(grantID, instanceURL, "read_resource:"+uri, readErr) {
					return nil, fmt.Errorf("upstream session expired for %s; reconnect to re-authenticate: %w", instanceURL, auth.ErrAuthExpired)
				}
				return nil, readErr
			}
			rt.touch()
			return &mcp.ReadResourceResult{
				Contents: []*mcp.ResourceContents{
					{
						URI:      uri,
						MIMEType: mimeType,
						Text:     text,
					},
				},
			}, nil
		})
	}

	for _, prompt := range prompts {
		if prompt == nil || strings.TrimSpace(prompt.Name) == "" {
			continue
		}
		p := *prompt
		name := p.Name
		server.AddPrompt(&p, func(callCtx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			tCtx, cancel := context.WithTimeout(callCtx, g.requestTimeout)
			defer cancel()
			res, promptErr := client.GetPrompt(tCtx, name, req.Params.Arguments)
			if promptErr != nil {
				if g.handleUpstreamCallError(grantID, instanceURL, "get_prompt:"+name, promptErr) {
					return nil, fmt.Errorf("upstream session expired for %s; reconnect to re-authenticate: %w", instanceURL, auth.ErrAuthExpired)
				}
				return nil, promptErr
			}
			rt.touch()
			return res, nil
		})
	}

	return rt, nil
}

// handleUpstreamCallError logs upstream failures, deletes expired grants, and
// evicts broken upstream MCP sessions so subsequent requests reconnect cleanly.
// Returns true when err represents an expired Polario OAuth session.
func (g *Gateway) handleUpstreamCallError(grantID, instanceURL, op string, err error) bool {
	g.logger.Warn("upstream MCP call failed",
		"grant_id", grantID,
		"instance_url", instanceURL,
		"op", op,
		"err", err,
	)
	g.evictStaleUpstreamClientIfNeeded(instanceURL, err)

	if errors.Is(err, auth.ErrAuthExpired) {
		if delErr := g.store.DeleteGrant(grantID); delErr != nil {
			g.logger.Warn("delete expired grant failed", "grant_id", grantID, "err", delErr)
		}
		g.evictGrantRuntime(grantID)
		return true
	}
	if shouldEvictRuntimeOnError(err) {
		g.logger.Info("evicting broken upstream MCP runtime",
			"grant_id", grantID,
			"instance_url", instanceURL,
			"op", op,
		)
		g.evictGrantRuntime(grantID)
	}
	return false
}

func (g *Gateway) evictStaleUpstreamClientIfNeeded(instanceURL string, err error) {
	var oauthErr *auth.OAuthError
	if errors.As(err, &oauthErr) && oauthErr.Code == "invalid_client" {
		if delErr := g.store.DeleteUpstreamClient(instanceURL, g.CallbackURL()); delErr != nil {
			g.logger.Warn("evict upstream client failed", "instance_url", instanceURL, "err", delErr)
		}
	}
}

// shouldEvictRuntimeOnError reports whether err indicates a permanently broken
// upstream StreamableClientTransport session (since MaxRetries: -1 leaves the
// SDK jsonrpc2 connection closed on transport/session failures).
func shouldEvictRuntimeOnError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, mcp.ErrConnectionClosed) ||
		errors.Is(err, mcp.ErrSessionMissing) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection closed") ||
		strings.Contains(msg, "session not found") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "calling ")
}

func (g *Gateway) evictGrantRuntime(grantID string) {
	g.runtimeMu.Lock()
	rt, ok := g.runtimes[grantID]
	if ok {
		delete(g.runtimes, grantID)
	}
	g.runtimeMu.Unlock()
	if ok && rt != nil {
		rt.close()
	}
}

func (g *Gateway) evictIdleRuntimes() {
	cutoff := time.Now().Add(-g.idleRuntimeTTL)
	var stale []*grantRuntime

	g.runtimeMu.Lock()
	for id, rt := range g.runtimes {
		if rt.idleSince().Before(cutoff) {
			stale = append(stale, rt)
			delete(g.runtimes, id)
		}
	}
	g.runtimeMu.Unlock()

	for _, rt := range stale {
		rt.close()
	}
}

func toolError(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{
			&mcp.TextContent{Text: msg},
		},
	}
}

func formatUnixExpiry(expiresAt int64) string {
	if expiresAt <= 0 {
		return "unknown"
	}
	return time.Unix(expiresAt, 0).UTC().Format(time.RFC3339)
}
