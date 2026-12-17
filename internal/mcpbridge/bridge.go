// Package mcpbridge implements a resilient MCP server bridge for Polario that
// allows defining the Polario environment and executing OAuth 2.1 + PKCE login
// directly from inside MCP chat hosts (LibreChat, Cursor, Claude Desktop).
package mcpbridge

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
	"github.com/plazzag/polario-cli/internal/mcpclient"
	"github.com/plazzag/polario-cli/internal/version"
)

const (
	defaultRequestTimeout = 30 * time.Second
	defaultLoginTimeout   = 5 * time.Minute
	startupConnectMaxWait = 5 * time.Second

	toolStatus         = "polario_status"
	toolSetEnvironment = "polario_set_environment"
	toolOAuthStart     = "polario_oauth_start"
	toolOAuthComplete  = "polario_oauth_complete"
	toolLogout         = "polario_logout"
	toolMCPTools       = "polario_mcp_tools"
	toolMCPCall        = "polario_mcp_call"
	toolMCPSkills      = "polario_mcp_skills"
)

var builtinToolNames = map[string]struct{}{
	toolStatus:         {},
	toolSetEnvironment: {},
	toolOAuthStart:     {},
	toolOAuthComplete:  {},
	toolLogout:         {},
	toolMCPTools:       {},
	toolMCPCall:        {},
	toolMCPSkills:      {},
}

const bridgeInstructions = `Polario MCP Bridge Server.

Required workflow before using any Polario CMS tools:
1. Call polario_status to inspect whether a Polario environment is already defined and authenticated.
2. If no Polario environment is defined yet (or the user wants to work with a different instance), ask the user for their Polario environment URL (e.g. https://meine-instanz.polario.de) and call polario_set_environment FIRST.
3. Only AFTER the Polario environment is defined, if authentication is required, call polario_oauth_start to start the OAuth 2.1 + PKCE SSO login process.
4. Show the returned authorizationUrl to the user in the chat so they can sign in via Polario SSO.
5. Once the user confirms they signed in (or pastes the redirect callback URL in Docker/remote setups), call polario_oauth_complete.
6. After authentication succeeds, use the Polario tools either directly (if your host refreshes tools automatically) or via polario_mcp_tools, polario_mcp_call, and polario_mcp_skills.`

// Options configures a Polario MCP bridge server instance.
type Options struct {
	Store          *config.Store
	HTTPClient     *http.Client
	RequestTimeout time.Duration
	LoginTimeout   time.Duration
	NoAutoConnect  bool
	NoBrowser      bool
	CallbackAddr   string
	RedirectURI    string
	Stderr         io.Writer
}

type pendingOAuth struct {
	instanceURL string
	profileName string
	session     *auth.LoginSession
	ctx         context.Context
	cancel      context.CancelFunc

	finalizeMu    sync.Mutex
	finalized     bool
	resultProfile config.Profile
	resultErr     error

	doneOnce sync.Once
	doneCh   chan struct{}
}

func (p *pendingOAuth) markDone() {
	p.doneOnce.Do(func() {
		close(p.doneCh)
	})
}

type upstreamSnapshot struct {
	instructions string
	tools        []*mcp.Tool
	skills       []*mcp.Resource
	prompts      []*mcp.Prompt
}

// Bridge manages an MCP server whose target Polario environment and OAuth 2.1
// authentication lifecycle can be controlled interactively from a chat session.
type Bridge struct {
	store          *config.Store
	httpClient     *http.Client
	requestTimeout time.Duration
	loginTimeout   time.Duration
	noAutoConnect  bool
	noBrowser      bool
	callbackAddr   string
	redirectURI    string
	stderr         io.Writer

	server *mcp.Server

	lifeCtx    context.Context
	lifeCancel context.CancelFunc

	mu                   sync.Mutex
	targetURL            string
	targetProfile        string
	connected            bool
	client               *mcpclient.Client
	activeProfile        config.Profile
	upstreamInstructions string
	upstreamTools        []*mcp.Tool
	upstreamSkills       []*mcp.Resource
	pending              *pendingOAuth

	syncMu               sync.Mutex
	upstreamToolNames    []string
	upstreamResourceURIs []string
	upstreamPromptNames  []string

	reconnectMu sync.Mutex
}

// New constructs a Bridge with all built-in environment, OAuth2, and universal
// proxy tools registered immediately so the MCP server can always start cleanly.
func New(opts Options) *Bridge {
	reqTimeout := opts.RequestTimeout
	if reqTimeout <= 0 {
		reqTimeout = defaultRequestTimeout
	}
	loginTimeout := opts.LoginTimeout
	if loginTimeout <= 0 {
		loginTimeout = defaultLoginTimeout
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	lifeCtx, lifeCancel := context.WithCancel(context.Background())

	b := &Bridge{
		store:          opts.Store,
		httpClient:     opts.HTTPClient,
		requestTimeout: reqTimeout,
		loginTimeout:   loginTimeout,
		noAutoConnect:  opts.NoAutoConnect,
		noBrowser:      opts.NoBrowser,
		callbackAddr:   strings.TrimSpace(opts.CallbackAddr),
		redirectURI:    strings.TrimSpace(opts.RedirectURI),
		stderr:         stderr,
		lifeCtx:        lifeCtx,
		lifeCancel:     lifeCancel,
	}

	b.server = mcp.NewServer(
		&mcp.Implementation{Name: "polario-cli-bridge", Version: version.Version},
		&mcp.ServerOptions{
			Instructions: bridgeInstructions,
			Capabilities: &mcp.ServerCapabilities{
				Tools:     &mcp.ToolCapabilities{ListChanged: true},
				Resources: &mcp.ResourceCapabilities{ListChanged: true},
				Prompts:   &mcp.PromptCapabilities{ListChanged: true},
			},
		},
	)

	b.registerBuiltinTools()
	b.registerProxyTools()
	return b
}

// Server returns the underlying MCP server.
func (b *Bridge) Server() *mcp.Server {
	return b.server
}

// Run starts the MCP server on the provided transport and cleans up resources on exit.
func (b *Bridge) Run(ctx context.Context, transport mcp.Transport) error {
	defer func() { _ = b.Close() }()
	return b.server.Run(ctx, transport)
}

// Close shuts down any pending OAuth login listener and active upstream MCP client.
func (b *Bridge) Close() error {
	b.lifeCancel()

	b.mu.Lock()
	pending := b.pending
	b.pending = nil
	client := b.client
	b.client = nil
	b.connected = false
	b.mu.Unlock()

	if pending != nil {
		pending.cancel()
		pending.session.Close()
		pending.markDone()
	}

	b.clearUpstreamRegistrations()

	if client != nil {
		return client.Close()
	}
	return nil
}

// TryAutoConnect attempts a non-fatal startup connection when a saved profile is
// available and NoAutoConnect is false. Errors are logged to stderr and never
// prevent the MCP server from starting.
func (b *Bridge) TryAutoConnect(ctx context.Context, profileOverride string) {
	if b.noAutoConnect || b.store == nil {
		return
	}

	profile, err := b.store.ResolveProfile(profileOverride)
	if err != nil {
		if !errors.Is(err, config.ErrNotLoggedIn) {
			b.logf("Warning: failed to load Polario profile on startup: %v", err)
		}
		return
	}

	connectTimeout := b.requestTimeout
	if connectTimeout > startupConnectMaxWait {
		connectTimeout = startupConnectMaxWait
	}
	connectCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()

	if err := b.connectProfile(connectCtx, profile); err != nil {
		if strings.TrimSpace(profileOverride) != "" || strings.TrimSpace(os.Getenv(config.EnvProfile)) != "" {
			b.mu.Lock()
			b.targetURL = profile.InstanceURL
			b.targetProfile = profile.Name
			b.mu.Unlock()
		}
		b.logf("Notice: Polario startup auto-connect for %q skipped (%v); authenticate in chat via polario_set_environment and polario_oauth_start", profile.InstanceURL, err)
	}
}
