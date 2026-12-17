package mcpbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/config"
)

func (b *Bridge) registerBuiltinTools() {
	b.server.AddTool(&mcp.Tool{
		Name:        toolStatus,
		Description: "Check the current Polario MCP bridge status: defined Polario environment, authentication state, connected upstream server info, pending OAuth2 login state, and saved profiles.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
	}, b.handleStatus)

	b.server.AddTool(&mcp.Tool{
		Name:        toolSetEnvironment,
		Description: "Define or switch the target Polario environment (instance URL or saved profile name) in the chat. Must be done before running the OAuth2 login process. If valid stored credentials already exist for this environment, connects automatically unless forceReauth is true.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"instanceUrl": {
					"type": "string",
					"description": "Polario environment URL, e.g. 'https://meine-instanz.polario.de' (https:// added automatically; /cms or /api/mcp suffixes stripped)."
				},
				"profile": {
					"type": "string",
					"description": "Optional saved profile name to select, or custom profile name to associate with instanceUrl."
				},
				"forceReauth": {
					"type": "boolean",
					"description": "If true, ignore saved credentials and require a fresh OAuth2 login via polario_oauth_start."
				}
			},
			"additionalProperties": false
		}`),
	}, b.handleSetEnvironment)

	b.server.AddTool(&mcp.Tool{
		Name:        toolOAuthStart,
		Description: "Start the OAuth 2.1 + PKCE SSO login process for the defined Polario environment. Requires that the Polario environment has already been defined via polario_set_environment (or provided as instanceUrl). Returns authorizationUrl to display to the user in the chat, then finish with polario_oauth_complete.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"instanceUrl": {
					"type": "string",
					"description": "Optional Polario environment URL. If omitted, uses the environment defined via polario_set_environment."
				},
				"profile": {
					"type": "string",
					"description": "Optional profile name override."
				},
				"noBrowser": {
					"type": "boolean",
					"description": "If true, do not attempt to launch a local browser window; only return authorizationUrl."
				}
			},
			"additionalProperties": false
		}`),
	}, b.handleOAuthStart)

	b.server.AddTool(&mcp.Tool{
		Name:        toolOAuthComplete,
		Description: "Check or complete the pending OAuth 2.1 login process started by polario_oauth_start. Automatically detects local browser callback completion, or accepts a pasted callbackUrl / authorization code for Docker or remote chat hosts.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"callbackUrl": {
					"type": "string",
					"description": "Full redirect URL from the user's browser address bar (e.g. 'http://127.0.0.1:12345/callback?code=...&state=...') when the loopback callback could not reach this server automatically (e.g. Docker/remote LibreChat)."
				},
				"code": {
					"type": "string",
					"description": "Raw OAuth2 authorization code fallback if only the code was copied."
				},
				"waitSeconds": {
					"type": "integer",
					"minimum": 0,
					"maximum": 30,
					"description": "Optional short wait in seconds (0-30, default 2) for an in-flight local browser callback."
				}
			},
			"additionalProperties": false
		}`),
	}, b.handleOAuthComplete)

	b.server.AddTool(&mcp.Tool{
		Name:        toolLogout,
		Description: "Disconnect from the active Polario environment, cancel any pending OAuth2 login, and optionally delete stored local credentials.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"deleteCredentials": {
					"type": "boolean",
					"description": "If true, also remove the stored OAuth2 profile from config.json."
				},
				"profile": {
					"type": "string",
					"description": "Optional profile name to delete (defaults to the current session profile)."
				}
			},
			"additionalProperties": false
		}`),
	}, b.handleLogout)
}

func (b *Bridge) handleStatus(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	b.mu.Lock()
	connected := b.connected
	targetURL := b.targetURL
	targetProfile := b.targetProfile
	activeProfile := b.activeProfile
	client := b.client
	toolsCount := len(b.upstreamTools)
	skillsCount := len(b.upstreamSkills)
	pending := b.pending
	b.mu.Unlock()

	resp := map[string]any{
		"connected":           connected,
		"environment":         targetURL,
		"profile":             targetProfile,
		"upstreamToolsCount":  toolsCount,
		"upstreamSkillsCount": skillsCount,
		"savedProfiles":       b.listSavedProfiles(),
	}

	if connected {
		resp["expiresAt"] = formatExpiry(activeProfile.ExpiresAt)
		if client != nil {
			if info := client.ServerInfo(); info != nil {
				resp["mcpServer"] = info.Name
				resp["mcpVersion"] = info.Version
			}
		}
		resp["nextAction"] = "Connected and ready. Use Polario tools directly or via polario_mcp_tools / polario_mcp_call / polario_mcp_skills."
		return jsonToolResult(resp), nil
	}

	if pending != nil {
		pending.finalizeMu.Lock()
		finalized := pending.finalized
		finalErr := pending.resultErr
		pending.finalizeMu.Unlock()

		if !finalized && time.Now().After(pending.session.ExpiresAt) {
			b.clearPendingIfCurrent(pending)
			pending.cancel()
			pending.session.Close()
			pending.markDone()
		} else {
			pendingInfo := map[string]any{
				"environment":      pending.instanceURL,
				"profile":          pending.profileName,
				"authorizationUrl": pending.session.AuthorizationURL,
				"redirectUri":      pending.session.RedirectURI,
				"expiresAt":        pending.session.ExpiresAt.UTC().Format(time.RFC3339),
				"finalized":        finalized,
			}
			if finalErr != nil {
				pendingInfo["error"] = finalErr.Error()
				resp["pendingOAuth"] = pendingInfo
				resp["nextAction"] = "The previous OAuth2 login attempt failed. Call polario_oauth_start to start a new login process."
			} else {
				resp["pendingOAuth"] = pendingInfo
				resp["nextAction"] = "OAuth2 login is in progress. Ask the user to open authorizationUrl and then call polario_oauth_complete."
			}
			return jsonToolResult(resp), nil
		}
	}

	if targetURL == "" {
		resp["nextAction"] = "No Polario environment is defined yet. Ask the user for their Polario environment URL (e.g. https://meine-instanz.polario.de) and call polario_set_environment first."
	} else {
		resp["nextAction"] = fmt.Sprintf("Polario environment %s is set, but not authenticated yet. Call polario_oauth_start to start the OAuth 2.1 login process.", targetURL)
	}
	return jsonToolResult(resp), nil
}

func (b *Bridge) handleSetEnvironment(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args struct {
		InstanceURL string `json:"instanceUrl"`
		Profile     string `json:"profile"`
		ForceReauth bool   `json:"forceReauth"`
	}
	if len(req.Params.Arguments) > 0 {
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return errorToolResult(fmt.Sprintf("invalid arguments: %v", err)), nil
		}
	}

	rawURL := strings.TrimSpace(args.InstanceURL)
	profileName := strings.TrimSpace(args.Profile)
	if rawURL == "" && profileName == "" {
		return errorToolResult("provide 'instanceUrl' (e.g. 'https://meine-instanz.polario.de') or a saved 'profile' name"), nil
	}

	var (
		normalizedURL string
		matched       *config.Profile
	)

	if rawURL != "" {
		var err error
		normalizedURL, err = config.NormalizeInstanceURL(rawURL)
		if err != nil {
			return errorToolResult(fmt.Sprintf("invalid Polario environment URL %q: %v", rawURL, err)), nil
		}
		if profileName == "" {
			profileName = config.DefaultProfileName(normalizedURL)
		}
		matched = b.findSavedProfile(profileName, normalizedURL)
	} else {
		matched = b.findSavedProfile(profileName, "")
		if matched == nil {
			return errorToolResult(fmt.Sprintf("saved profile %q not found; provide 'instanceUrl' to configure a new Polario environment", profileName)), nil
		}
		normalizedURL = matched.InstanceURL
		profileName = matched.Name
	}

	b.cancelPendingOAuth()
	b.disconnectUpstream(false)

	b.mu.Lock()
	b.targetURL = normalizedURL
	b.targetProfile = profileName
	b.mu.Unlock()

	if matched != nil && !args.ForceReauth {
		connectCtx, cancel := context.WithTimeout(ctx, b.requestTimeout)
		defer cancel()

		err := b.connectProfile(connectCtx, *matched)
		if err == nil {
			if b.store != nil {
				_ = b.store.SetActive(matched.Name)
			}
			return jsonToolResult(b.connectedSummary("Connected to Polario environment using saved OAuth2 credentials.")), nil
		}
		return jsonToolResult(map[string]any{
			"status":      "auth_required",
			"environment": normalizedURL,
			"profile":     profileName,
			"reason":      fmt.Sprintf("Saved credentials could not connect: %v", err),
			"nextAction":  "Call polario_oauth_start to run the OAuth 2.1 + PKCE login process for this Polario environment.",
		}), nil
	}

	return jsonToolResult(map[string]any{
		"status":      "auth_required",
		"environment": normalizedURL,
		"profile":     profileName,
		"nextAction":  "Polario environment is defined. Now call polario_oauth_start to start the OAuth 2.1 + PKCE SSO login process.",
	}), nil
}

func (b *Bridge) handleLogout(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args struct {
		DeleteCredentials bool   `json:"deleteCredentials"`
		Profile           string `json:"profile"`
	}
	if len(req.Params.Arguments) > 0 {
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return errorToolResult(fmt.Sprintf("invalid arguments: %v", err)), nil
		}
	}

	b.mu.Lock()
	prevProfile := b.targetProfile
	prevURL := b.targetURL
	b.mu.Unlock()

	b.cancelPendingOAuth()
	b.disconnectUpstream(true)

	deleted := false
	targetDelete := strings.TrimSpace(args.Profile)
	if targetDelete == "" {
		targetDelete = prevProfile
	}
	if args.DeleteCredentials && b.store != nil && targetDelete != "" {
		if err := b.store.DeleteProfile(targetDelete); err == nil {
			deleted = true
		}
	}

	return jsonToolResult(map[string]any{
		"status":              "disconnected",
		"previousEnvironment": prevURL,
		"previousProfile":     prevProfile,
		"credentialsDeleted":  deleted,
		"nextAction":          "Disconnected. Call polario_set_environment when you want to connect to a Polario environment.",
	}), nil
}

func (b *Bridge) findSavedProfile(profileName, normalizedURL string) *config.Profile {
	if b.store == nil {
		return nil
	}
	cfg, err := b.store.Load()
	if err != nil {
		return nil
	}
	if profileName != "" {
		if p, ok := cfg.Profiles[profileName]; ok {
			if normalizedURL == "" || p.InstanceURL == normalizedURL {
				cp := p
				return &cp
			}
		}
	}
	if normalizedURL != "" {
		names := make([]string, 0, len(cfg.Profiles))
		for name := range cfg.Profiles {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			p := cfg.Profiles[name]
			if p.InstanceURL == normalizedURL {
				cp := p
				return &cp
			}
		}
	}
	return nil
}

func (b *Bridge) listSavedProfiles() []map[string]any {
	if b.store == nil {
		return []map[string]any{}
	}
	cfg, err := b.store.Load()
	if err != nil {
		return []map[string]any{}
	}
	names := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)

	items := make([]map[string]any, 0, len(names))
	for _, name := range names {
		p := cfg.Profiles[name]
		items = append(items, map[string]any{
			"name":        p.Name,
			"instanceUrl": p.InstanceURL,
			"expiresAt":   formatExpiry(p.ExpiresAt),
			"active":      name == cfg.ActiveProfile,
		})
	}
	return items
}

func (b *Bridge) connectedSummary(message string) map[string]any {
	b.mu.Lock()
	targetURL := b.targetURL
	targetProfile := b.targetProfile
	profile := b.activeProfile
	client := b.client
	toolsCount := len(b.upstreamTools)
	skillsCount := len(b.upstreamSkills)
	instructions := b.upstreamInstructions
	b.mu.Unlock()

	summary := map[string]any{
		"status":              "connected",
		"message":             message,
		"environment":         targetURL,
		"profile":             targetProfile,
		"expiresAt":           formatExpiry(profile.ExpiresAt),
		"upstreamToolsCount":  toolsCount,
		"upstreamSkillsCount": skillsCount,
	}
	if client != nil {
		if info := client.ServerInfo(); info != nil {
			summary["mcpServer"] = info.Name
			summary["mcpVersion"] = info.Version
		}
	}
	if instructions != "" {
		summary["instructions"] = instructions
	}
	return summary
}
