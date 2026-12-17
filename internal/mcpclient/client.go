package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/config"
	"github.com/plazzag/polario-cli/internal/version"
)

const (
	skillURIPrefix     = "polario://skills/"
	maxPaginationPages = 100
)

// Client wraps a stateless Streamable HTTP MCP ClientSession backed by an
// auto-refreshing OAuth 2.1 TokenManager.
type Client struct {
	tokens    *TokenManager
	sdkClient *mcp.Client
	session   *mcp.ClientSession
}

// ConnectOptions configures upstream MCP client connectivity and token persistence.
type ConnectOptions struct {
	Store      *config.Store
	OnRefresh  func(config.Profile) error
	HTTPClient *http.Client
	Timeout    time.Duration
}

// Connect creates a TokenManager, configures a stateless Streamable HTTP MCP
// transport with bearer auth and 401 refresh-retry, and initializes the session.
func Connect(ctx context.Context, store *config.Store, profile config.Profile, timeout time.Duration) (*Client, error) {
	return ConnectWithOptions(ctx, profile, ConnectOptions{
		Store:   store,
		Timeout: timeout,
	})
}

// ConnectWithOptions creates a TokenManager and initializes a stateless Streamable
// HTTP MCP client session with customizable persistence and HTTP transport.
func ConnectWithOptions(ctx context.Context, profile config.Profile, opts ConnectOptions) (*Client, error) {
	if opts.Store != nil && opts.OnRefresh != nil {
		return nil, errors.New("mcpclient: Store and OnRefresh are mutually exclusive")
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultHTTPTimeout
	}

	endpoint := strings.TrimSpace(profile.Resource)
	if endpoint == "" && strings.TrimSpace(profile.InstanceURL) != "" {
		endpoint = strings.TrimRight(strings.TrimSpace(profile.InstanceURL), "/") + "/api/mcp"
	}
	if endpoint == "" {
		return nil, errors.New("mcp resource endpoint is required")
	}

	refreshHTTP := &http.Client{Timeout: timeout}
	if opts.HTTPClient != nil {
		cloned := *opts.HTTPClient
		if cloned.Timeout <= 0 {
			cloned.Timeout = timeout
		}
		refreshHTTP = &cloned
	}

	var tokens *TokenManager
	if opts.OnRefresh != nil {
		tokens = NewTokenManagerWithCallback(profile, refreshHTTP, opts.OnRefresh)
	} else {
		tokens = NewTokenManager(opts.Store, profile, refreshHTTP)
	}

	authedHTTP := *refreshHTTP
	authedHTTP.Transport = newBearerRoundTripper(refreshHTTP.Transport, tokens)

	transport := &mcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           &authedHTTP,
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}

	sdkClient := mcp.NewClient(&mcp.Implementation{
		Name:    "polario-cli",
		Version: version.Version,
	}, nil)

	session, err := sdkClient.Connect(ctx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("connect mcp %s: %w", endpoint, err)
	}

	return &Client{
		tokens:    tokens,
		sdkClient: sdkClient,
		session:   session,
	}, nil
}

// Close closes the underlying MCP client session.
func (c *Client) Close() error {
	if c == nil || c.session == nil {
		return nil
	}
	return c.session.Close()
}

// Instructions returns the server instructions from the MCP initialize result.
func (c *Client) Instructions() string {
	if c == nil || c.session == nil {
		return ""
	}
	initRes := c.session.InitializeResult()
	if initRes == nil {
		return ""
	}
	return initRes.Instructions
}

// ServerInfo returns the server implementation metadata from the MCP initialize result.
func (c *Client) ServerInfo() *mcp.Implementation {
	if c == nil || c.session == nil {
		return nil
	}
	initRes := c.session.InitializeResult()
	if initRes == nil {
		return nil
	}
	return initRes.ServerInfo
}

// ListTools retrieves all available MCP tools across all pagination cursors.
func (c *Client) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	var (
		tools  []*mcp.Tool
		cursor string
	)
	seen := make(map[string]struct{})

	for page := 0; page < maxPaginationPages; page++ {
		res, err := c.session.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, fmt.Errorf("list tools: %w", err)
		}
		tools = append(tools, res.Tools...)
		if res.NextCursor == "" {
			return tools, nil
		}
		if _, dup := seen[res.NextCursor]; dup {
			return nil, fmt.Errorf("list tools: repeated pagination cursor %q", res.NextCursor)
		}
		seen[res.NextCursor] = struct{}{}
		cursor = res.NextCursor
	}

	return nil, fmt.Errorf("list tools: exceeded maximum pagination pages (%d)", maxPaginationPages)
}

// DescribeTool returns the exact MCP tool matching name or an error if not found.
func (c *Client) DescribeTool(ctx context.Context, name string) (*mcp.Tool, error) {
	tools, err := c.ListTools(ctx)
	if err != nil {
		return nil, err
	}

	for _, tool := range tools {
		if tool != nil && tool.Name == name {
			return tool, nil
		}
	}

	return nil, fmt.Errorf("tool %q not found", name)
}

// CallTool invokes an MCP tool with the provided arguments map.
func (c *Client) CallTool(ctx context.Context, name string, arguments map[string]any) (*mcp.CallToolResult, error) {
	res, err := c.session.CallTool(ctx, &mcp.CallToolParams{
		Name:      name,
		Arguments: arguments,
	})
	if err != nil {
		return nil, fmt.Errorf("call tool %q: %w", name, err)
	}
	return res, nil
}

// ListSkills retrieves all MCP resources whose URI begins with "polario://skills/".
func (c *Client) ListSkills(ctx context.Context) ([]*mcp.Resource, error) {
	var (
		skills []*mcp.Resource
		cursor string
	)
	seen := make(map[string]struct{})

	for page := 0; page < maxPaginationPages; page++ {
		res, err := c.session.ListResources(ctx, &mcp.ListResourcesParams{Cursor: cursor})
		if err != nil {
			return nil, fmt.Errorf("list resources: %w", err)
		}
		for _, r := range res.Resources {
			if r != nil && strings.HasPrefix(r.URI, skillURIPrefix) {
				skills = append(skills, r)
			}
		}
		if res.NextCursor == "" {
			return skills, nil
		}
		if _, dup := seen[res.NextCursor]; dup {
			return nil, fmt.Errorf("list resources: repeated pagination cursor %q", res.NextCursor)
		}
		seen[res.NextCursor] = struct{}{}
		cursor = res.NextCursor
	}

	return nil, fmt.Errorf("list resources: exceeded maximum pagination pages (%d)", maxPaginationPages)
}

// GetSkill reads a Polario skill resource by short name or full URI and joins its text contents.
func (c *Client) GetSkill(ctx context.Context, name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", errors.New("skill name must not be empty")
	}

	uri := skillURIPrefix + strings.TrimPrefix(trimmed, skillURIPrefix)
	res, err := c.session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		return "", fmt.Errorf("read skill %q: %w", uri, err)
	}

	parts := make([]string, 0, len(res.Contents))
	for _, content := range res.Contents {
		if content != nil && content.Text != "" {
			parts = append(parts, content.Text)
		}
	}

	return strings.Join(parts, "\n"), nil
}

// ListPrompts retrieves all available MCP prompts across all pagination cursors.
func (c *Client) ListPrompts(ctx context.Context) ([]*mcp.Prompt, error) {
	var (
		prompts []*mcp.Prompt
		cursor  string
	)
	seen := make(map[string]struct{})

	for page := 0; page < maxPaginationPages; page++ {
		res, err := c.session.ListPrompts(ctx, &mcp.ListPromptsParams{Cursor: cursor})
		if err != nil {
			return nil, fmt.Errorf("list prompts: %w", err)
		}
		prompts = append(prompts, res.Prompts...)
		if res.NextCursor == "" {
			return prompts, nil
		}
		if _, dup := seen[res.NextCursor]; dup {
			return nil, fmt.Errorf("list prompts: repeated pagination cursor %q", res.NextCursor)
		}
		seen[res.NextCursor] = struct{}{}
		cursor = res.NextCursor
	}

	return nil, fmt.Errorf("list prompts: exceeded maximum pagination pages (%d)", maxPaginationPages)
}

// GetPrompt fetches a rendered MCP prompt by name and arguments.
func (c *Client) GetPrompt(ctx context.Context, name string, args map[string]string) (*mcp.GetPromptResult, error) {
	res, err := c.session.GetPrompt(ctx, &mcp.GetPromptParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		return nil, fmt.Errorf("get prompt %q: %w", name, err)
	}
	return res, nil
}

// TokenManager returns the client's underlying TokenManager.
func (c *Client) TokenManager() *TokenManager {
	if c == nil {
		return nil
	}
	return c.tokens
}
