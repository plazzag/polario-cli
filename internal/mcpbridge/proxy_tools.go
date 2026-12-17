package mcpbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/auth"
)

const skillURIPrefix = "polario://skills/"

func (b *Bridge) registerProxyTools() {
	b.server.AddTool(&mcp.Tool{
		Name:        toolMCPTools,
		Description: "List all upstream Polario MCP tools available for the currently connected Polario environment, or inspect the exact JSON schema of a specific tool. Always works even in MCP chat hosts that do not refresh tools dynamically after OAuth2 login.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"toolName": {
					"type": "string",
					"description": "Exact upstream tool name to describe with full input/output JSON schema."
				},
				"filter": {
					"type": "string",
					"description": "Optional case-insensitive substring filter when listing tools."
				},
				"includeInstructions": {
					"type": "boolean",
					"description": "Include the upstream Polario MCP server instructions in the response."
				}
			},
			"additionalProperties": false
		}`),
	}, b.handleMCPTools)

	b.server.AddTool(&mcp.Tool{
		Name:        toolMCPCall,
		Description: "Invoke any upstream Polario MCP tool by name on the currently connected Polario environment. Always works even in MCP chat hosts that do not refresh tools dynamically after OAuth2 login.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["name"],
			"properties": {
				"name": {
					"type": "string",
					"description": "Exact upstream Polario MCP tool name (inspect available tools with polario_mcp_tools)."
				},
				"arguments": {
					"type": "object",
					"description": "JSON object arguments matching the upstream tool's inputSchema."
				}
			},
			"additionalProperties": false
		}`),
	}, b.handleMCPCall)

	b.server.AddTool(&mcp.Tool{
		Name:        toolMCPSkills,
		Description: "List Polario MCP workflow skill guides from the connected environment, or read a specific skill by short name or URI.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"name": {
					"type": "string",
					"description": "Optional skill short name (e.g. 'event-bootstrap') or full URI ('polario://skills/event-bootstrap'). Omit to list all available skills."
				}
			},
			"additionalProperties": false
		}`),
	}, b.handleMCPSkills)
}

func notConnectedMessage(targetURL string) string {
	if targetURL == "" {
		return "No Polario environment is defined yet. Ask the user for their Polario environment URL and call polario_set_environment first, then run polario_oauth_start."
	}
	return fmt.Sprintf("Not authenticated for Polario environment %s yet. Call polario_oauth_start to run the OAuth 2.1 login process.", targetURL)
}

func (b *Bridge) handleMCPTools(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args struct {
		ToolName            string `json:"toolName"`
		Filter              string `json:"filter"`
		IncludeInstructions bool   `json:"includeInstructions"`
	}
	if len(req.Params.Arguments) > 0 {
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return errorToolResult(fmt.Sprintf("invalid arguments: %v", err)), nil
		}
	}

	b.mu.Lock()
	connected := b.connected
	targetURL := b.targetURL
	tools := append([]*mcp.Tool(nil), b.upstreamTools...)
	instructions := b.upstreamInstructions
	b.mu.Unlock()

	if !connected {
		return errorToolResult(notConnectedMessage(targetURL)), nil
	}

	if toolName := strings.TrimSpace(args.ToolName); toolName != "" {
		for _, t := range tools {
			if t != nil && t.Name == toolName {
				payload := map[string]any{
					"environment": targetURL,
					"tool":        t,
				}
				if args.IncludeInstructions {
					payload["instructions"] = instructions
				}
				return jsonToolResult(payload), nil
			}
		}
		return errorToolResult(fmt.Sprintf("upstream Polario tool %q not found", toolName)), nil
	}

	filterLower := strings.ToLower(strings.TrimSpace(args.Filter))
	items := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		if t == nil {
			continue
		}
		if filterLower != "" &&
			!strings.Contains(strings.ToLower(t.Name), filterLower) &&
			!strings.Contains(strings.ToLower(t.Description), filterLower) {
			continue
		}
		items = append(items, map[string]any{
			"name":        t.Name,
			"description": t.Description,
		})
	}

	payload := map[string]any{
		"environment": targetURL,
		"count":       len(items),
		"tools":       items,
	}
	if args.IncludeInstructions {
		payload["instructions"] = instructions
	}
	return jsonToolResult(payload), nil
}

func (b *Bridge) handleMCPCall(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if len(req.Params.Arguments) > 0 {
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return errorToolResult(fmt.Sprintf("invalid arguments: %v", err)), nil
		}
	}

	name := strings.TrimSpace(args.Name)
	if name == "" {
		return errorToolResult("argument 'name' is required"), nil
	}

	return b.invokeUpstreamTool(ctx, name, args.Arguments), nil
}

func (b *Bridge) handleMCPSkills(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args struct {
		Name string `json:"name"`
	}
	if len(req.Params.Arguments) > 0 {
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return errorToolResult(fmt.Sprintf("invalid arguments: %v", err)), nil
		}
	}

	b.mu.Lock()
	connected := b.connected
	targetURL := b.targetURL
	skills := append([]*mcp.Resource(nil), b.upstreamSkills...)
	b.mu.Unlock()

	if !connected {
		return errorToolResult(notConnectedMessage(targetURL)), nil
	}

	if skillName := strings.TrimSpace(args.Name); skillName != "" {
		callCtx, cancel := context.WithTimeout(ctx, b.requestTimeout)
		defer cancel()

		client, targetURL, err := b.ensureClient(callCtx)
		if err != nil {
			if errors.Is(err, auth.ErrAuthExpired) {
				return errorToolResult(fmt.Sprintf("Polario OAuth2 session expired for %s (%v). Call polario_oauth_start to sign in again.", targetURL, err)), nil
			}
			return errorToolResult(fmt.Sprintf("reconnect to Polario environment %s failed: %v", targetURL, err)), nil
		}
		if client == nil {
			return errorToolResult(notConnectedMessage(targetURL)), nil
		}

		content, err := client.GetSkill(callCtx, skillName)
		if err != nil {
			if b.handleUpstreamError(client, err) {
				return errorToolResult(fmt.Sprintf("Polario OAuth2 session expired for %s (%v). Call polario_oauth_start to sign in again.", targetURL, err)), nil
			}
			return errorToolResult(fmt.Sprintf("read Polario skill %q: %v", skillName, err)), nil
		}
		return jsonToolResult(map[string]any{
			"environment": targetURL,
			"name":        strings.TrimPrefix(skillName, skillURIPrefix),
			"content":     content,
		}), nil
	}

	items := make([]map[string]any, 0, len(skills))
	for _, r := range skills {
		if r == nil {
			continue
		}
		items = append(items, map[string]any{
			"name":        strings.TrimPrefix(r.URI, skillURIPrefix),
			"uri":         r.URI,
			"title":       r.Title,
			"description": r.Description,
		})
	}
	return jsonToolResult(map[string]any{
		"environment": targetURL,
		"count":       len(items),
		"skills":      items,
	}), nil
}
