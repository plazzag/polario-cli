package mcpbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
	"github.com/plazzag/polario-cli/internal/mcpclient"
)

func (b *Bridge) connectProfile(ctx context.Context, profile config.Profile) error {
	client, err := mcpclient.ConnectWithOptions(ctx, profile, mcpclient.ConnectOptions{
		Store:      b.store,
		HTTPClient: b.httpClient,
		Timeout:    b.requestTimeout,
	})
	if err != nil {
		return err
	}

	snap, err := fetchUpstreamSnapshot(ctx, client)
	if err != nil {
		_ = client.Close()
		return err
	}

	resolved := client.TokenManager().Profile()
	b.installUpstream(client, resolved, snap)
	return nil
}

func fetchUpstreamSnapshot(ctx context.Context, client *mcpclient.Client) (upstreamSnapshot, error) {
	tools, err := client.ListTools(ctx)
	if err != nil {
		return upstreamSnapshot{}, err
	}
	skills, _ := client.ListSkills(ctx)
	prompts, _ := client.ListPrompts(ctx)

	return upstreamSnapshot{
		instructions: client.Instructions(),
		tools:        tools,
		skills:       skills,
		prompts:      prompts,
	}, nil
}

func (b *Bridge) installUpstream(client *mcpclient.Client, profile config.Profile, snap upstreamSnapshot) {
	b.mu.Lock()
	oldClient := b.client
	b.client = client
	b.activeProfile = profile
	b.targetURL = profile.InstanceURL
	b.targetProfile = profile.Name
	b.connected = true
	b.upstreamInstructions = snap.instructions
	b.upstreamTools = snap.tools
	b.upstreamSkills = snap.skills
	b.mu.Unlock()

	if oldClient != nil && oldClient != client {
		_ = oldClient.Close()
	}

	b.syncUpstreamRegistrations(snap)
}

func (b *Bridge) disconnectUpstream(clearTarget bool) {
	b.mu.Lock()
	oldClient := b.client
	b.client = nil
	b.connected = false
	b.activeProfile = config.Profile{}
	b.upstreamInstructions = ""
	b.upstreamTools = nil
	b.upstreamSkills = nil
	if clearTarget {
		b.targetURL = ""
		b.targetProfile = ""
	}
	b.mu.Unlock()

	if oldClient != nil {
		_ = oldClient.Close()
	}
	b.clearUpstreamRegistrations()
}

func (b *Bridge) cancelPendingOAuth() {
	b.mu.Lock()
	pending := b.pending
	b.pending = nil
	b.mu.Unlock()

	if pending != nil {
		pending.cancel()
		pending.session.Close()
		pending.markDone()
	}
}

func (b *Bridge) clearUpstreamRegistrations() {
	b.syncMu.Lock()
	defer b.syncMu.Unlock()

	if len(b.upstreamToolNames) > 0 {
		b.server.RemoveTools(b.upstreamToolNames...)
		b.upstreamToolNames = nil
	}
	if len(b.upstreamResourceURIs) > 0 {
		b.server.RemoveResources(b.upstreamResourceURIs...)
		b.upstreamResourceURIs = nil
	}
	if len(b.upstreamPromptNames) > 0 {
		b.server.RemovePrompts(b.upstreamPromptNames...)
		b.upstreamPromptNames = nil
	}
}

func (b *Bridge) syncUpstreamRegistrations(snap upstreamSnapshot) {
	b.syncMu.Lock()
	defer b.syncMu.Unlock()

	if len(b.upstreamToolNames) > 0 {
		b.server.RemoveTools(b.upstreamToolNames...)
		b.upstreamToolNames = nil
	}
	if len(b.upstreamResourceURIs) > 0 {
		b.server.RemoveResources(b.upstreamResourceURIs...)
		b.upstreamResourceURIs = nil
	}
	if len(b.upstreamPromptNames) > 0 {
		b.server.RemovePrompts(b.upstreamPromptNames...)
		b.upstreamPromptNames = nil
	}

	for _, tool := range snap.tools {
		if tool == nil || strings.TrimSpace(tool.Name) == "" {
			continue
		}
		if _, reserved := builtinToolNames[tool.Name]; reserved {
			b.logf("Warning: skipping upstream tool %q because it collides with a built-in bridge tool", tool.Name)
			continue
		}
		sanitized := sanitizeTool(tool)
		toolName := sanitized.Name
		b.server.AddTool(sanitized, func(callCtx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args map[string]any
			if len(req.Params.Arguments) > 0 {
				if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
					return errorToolResult(fmt.Sprintf("invalid JSON arguments for %q: %v", toolName, err)), nil
				}
			}
			return b.invokeUpstreamTool(callCtx, toolName, args), nil
		})
		b.upstreamToolNames = append(b.upstreamToolNames, toolName)
	}

	for _, res := range snap.skills {
		if res == nil || strings.TrimSpace(res.URI) == "" {
			continue
		}
		r := *res
		uri := r.URI
		mimeType := r.MIMEType
		b.server.AddResource(&r, func(callCtx context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			reqCtx, cancel := context.WithTimeout(callCtx, b.requestTimeout)
			defer cancel()

			client, _, err := b.ensureClient(reqCtx)
			if err != nil {
				return nil, err
			}
			if client == nil {
				return nil, errors.New("not connected to a Polario environment")
			}
			text, err := client.GetSkill(reqCtx, uri)
			if err != nil {
				b.handleUpstreamError(client, err)
				return nil, err
			}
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
		b.upstreamResourceURIs = append(b.upstreamResourceURIs, uri)
	}

	for _, prompt := range snap.prompts {
		if prompt == nil || strings.TrimSpace(prompt.Name) == "" {
			continue
		}
		p := *prompt
		name := p.Name
		b.server.AddPrompt(&p, func(callCtx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			reqCtx, cancel := context.WithTimeout(callCtx, b.requestTimeout)
			defer cancel()

			client, _, err := b.ensureClient(reqCtx)
			if err != nil {
				return nil, err
			}
			if client == nil {
				return nil, errors.New("not connected to a Polario environment")
			}
			res, err := client.GetPrompt(reqCtx, name, req.Params.Arguments)
			if err != nil {
				b.handleUpstreamError(client, err)
				return nil, err
			}
			return res, nil
		})
		b.upstreamPromptNames = append(b.upstreamPromptNames, name)
	}
}

func (b *Bridge) ensureClient(ctx context.Context) (*mcpclient.Client, string, error) {
	b.mu.Lock()
	connected := b.connected
	client := b.client
	targetURL := b.targetURL
	b.mu.Unlock()

	if !connected {
		return nil, targetURL, nil
	}
	if client != nil {
		return client, targetURL, nil
	}

	b.reconnectMu.Lock()
	defer b.reconnectMu.Unlock()

	b.mu.Lock()
	connected = b.connected
	client = b.client
	targetURL = b.targetURL
	profile := b.activeProfile
	b.mu.Unlock()

	if !connected {
		return nil, targetURL, nil
	}
	if client != nil {
		return client, targetURL, nil
	}

	newClient, err := mcpclient.ConnectWithOptions(ctx, profile, mcpclient.ConnectOptions{
		Store:      b.store,
		HTTPClient: b.httpClient,
		Timeout:    b.requestTimeout,
	})
	if err != nil {
		if errors.Is(err, auth.ErrAuthExpired) {
			b.disconnectUpstream(false)
		}
		return nil, targetURL, err
	}

	b.mu.Lock()
	if !b.connected || b.targetURL != profile.InstanceURL || b.client != nil {
		existing := b.client
		currentURL := b.targetURL
		b.mu.Unlock()
		_ = newClient.Close()
		return existing, currentURL, nil
	}
	b.client = newClient
	b.activeProfile = newClient.TokenManager().Profile()
	currentURL := b.targetURL
	b.mu.Unlock()

	return newClient, currentURL, nil
}

func (b *Bridge) evictBrokenClient(broken *mcpclient.Client) {
	if broken == nil {
		return
	}
	b.mu.Lock()
	if b.client != broken {
		b.mu.Unlock()
		return
	}
	if tm := broken.TokenManager(); tm != nil {
		b.activeProfile = tm.Profile()
	}
	b.client = nil
	b.mu.Unlock()

	_ = broken.Close()
}

func (b *Bridge) handleUpstreamError(client *mcpclient.Client, err error) bool {
	if errors.Is(err, auth.ErrAuthExpired) {
		b.disconnectUpstream(false)
		return true
	}
	if shouldReconnectOnError(err) {
		b.evictBrokenClient(client)
	}
	return false
}

// shouldReconnectOnError reports whether err indicates a permanently closed
// upstream StreamableClientTransport session (with MaxRetries: -1, non-JSON-RPC
// transport/session errors leave the SDK connection closed).
func shouldReconnectOnError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, mcp.ErrConnectionClosed) || errors.Is(err, mcp.ErrSessionMissing) {
		return true
	}
	var jerr *jsonrpc.Error
	return !errors.As(err, &jerr)
}

func (b *Bridge) invokeUpstreamTool(ctx context.Context, name string, args map[string]any) *mcp.CallToolResult {
	callCtx, cancel := context.WithTimeout(ctx, b.requestTimeout)
	defer cancel()

	client, targetURL, err := b.ensureClient(callCtx)
	if err != nil {
		if errors.Is(err, auth.ErrAuthExpired) {
			return errorToolResult(fmt.Sprintf("Polario OAuth2 session expired for %s (%v). Call polario_oauth_start to sign in again.", targetURL, err))
		}
		return errorToolResult(fmt.Sprintf("Reconnect to Polario environment %s failed: %v", targetURL, err))
	}
	if client == nil {
		if targetURL == "" {
			return errorToolResult("No Polario environment is defined yet. Ask the user for their Polario environment URL and call polario_set_environment, then run polario_oauth_start.")
		}
		return errorToolResult(fmt.Sprintf("Not authenticated for Polario environment %s. Call polario_oauth_start to begin OAuth 2.1 login.", targetURL))
	}

	if args == nil {
		args = map[string]any{}
	}

	res, err := client.CallTool(callCtx, name, args)
	if err != nil {
		if b.handleUpstreamError(client, err) {
			return errorToolResult(fmt.Sprintf("Polario OAuth2 session expired for %s (%v). Call polario_oauth_start to sign in again.", targetURL, err))
		}
		return errorToolResult(fmt.Sprintf("Upstream Polario tool %q failed: %v", name, err))
	}
	return res
}

// sanitizeTool clones t and ensures InputSchema/OutputSchema cannot cause
// mcp.Server.AddTool to panic on unexpected upstream schema shapes.
func sanitizeTool(t *mcp.Tool) *mcp.Tool {
	return mcpclient.SanitizeTool(t)
}

func (b *Bridge) logf(format string, args ...any) {
	if b.stderr == nil {
		return
	}
	_, _ = fmt.Fprintf(b.stderr, "[polario-mcp] "+format+"\n", args...)
}

func jsonToolResult(payload any) *mcp.CallToolResult {
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return errorToolResult(fmt.Sprintf("marshal tool response: %v", err))
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: string(raw)},
		},
		StructuredContent: payload,
	}
}

func errorToolResult(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{
			&mcp.TextContent{Text: msg},
		},
	}
}

func formatExpiry(expiresAt int64) string {
	if expiresAt <= 0 {
		return "unknown"
	}
	return time.Unix(expiresAt, 0).UTC().Format(time.RFC3339)
}
