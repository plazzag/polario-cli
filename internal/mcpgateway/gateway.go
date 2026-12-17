package mcpgateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
)

const (
	defaultRequestTimeout  = 30 * time.Second
	defaultAccessTokenTTL  = 1 * time.Hour
	defaultRefreshTokenTTL = 30 * 24 * time.Hour
	defaultAuthTxnTTL      = 10 * time.Minute
	defaultAuthCodeTTL     = 5 * time.Minute
	defaultIdleRuntimeTTL  = 30 * time.Minute
	maxOAuthBodyBytes      = 1 << 20
	maxPendingAuthEntries  = 1000
	csrfCookieName         = "polario_mcp_csrf"
	upstreamClientName     = "Polario MCP Gateway"
)

// Options configures a Streamable HTTP Polario MCP Gateway + OAuth 2.1 Broker.
type Options struct {
	PublicURL        string
	Store            *Store
	HTTPClient       *http.Client
	RequestTimeout   time.Duration
	DefaultInstance  string
	AllowedInstances []string
	AccessTokenTTL   time.Duration
	RefreshTokenTTL  time.Duration
	IdleRuntimeTTL   time.Duration
	Stderr           io.Writer
	Logger           *slog.Logger
}

type lockEntry struct {
	mu   sync.Mutex
	refs int
}

type pendingAuth struct {
	ID            string
	CSRFToken     string
	ClientID      string
	ClientName    string
	RedirectURI   string
	State         string
	CodeChallenge string
	Scope         string
	Resource      string
	ExpiresAt     time.Time
}

type pendingUpstream struct {
	AuthTxnID            string
	UpstreamState        string
	DownstreamClientID   string
	DownstreamRedirect   string
	DownstreamState      string
	DownstreamChallenge  string
	DownstreamScope      string
	DownstreamResource   string
	InstanceURL          string
	Discovery            auth.DiscoveryResult
	UpstreamClientID     string
	UpstreamCodeVerifier string
	ExpiresAt            time.Time
}

type pendingAuthCode struct {
	Code                string
	DownstreamClientID  string
	DownstreamRedirect  string
	DownstreamChallenge string
	DownstreamScope     string
	DownstreamResource  string
	Upstream            config.Profile
	ExpiresAt           time.Time
}

// Gateway serves an OAuth 2.1 protected Streamable HTTP MCP endpoint that brokers
// authentication and tool/skill/prompt execution to user-selected Polario instances.
type Gateway struct {
	publicURL       string
	isHTTPS         bool
	isLoopback      bool
	store           *Store
	httpClient      *http.Client
	requestTimeout  time.Duration
	defaultInstance string
	policy          *InstancePolicy
	accessTokenTTL  time.Duration
	refreshTokenTTL time.Duration
	idleRuntimeTTL  time.Duration
	logger          *slog.Logger

	mux        *http.ServeMux
	handler    http.Handler
	mcpHandler http.Handler

	ephemeralMu sync.Mutex
	authTxns    map[string]pendingAuth
	upstream    map[string]pendingUpstream
	authCodes   map[string]pendingAuthCode

	dcrMu    sync.Mutex
	dcrLocks map[string]*lockEntry

	runtimeMu sync.Mutex
	runtimes  map[string]*grantRuntime
	initLocks map[string]*lockEntry
}

// New validates opts and builds a ready-to-serve Gateway.
func New(opts Options) (*Gateway, error) {
	publicURL, isHTTPS, isLoopback, err := normalizePublicURL(opts.PublicURL)
	if err != nil {
		return nil, err
	}

	policy, err := ParseInstancePolicy(opts.AllowedInstances)
	if err != nil {
		return nil, err
	}

	defaultInst := strings.TrimSpace(opts.DefaultInstance)
	if defaultInst != "" {
		norm, err := config.NormalizeInstanceURL(defaultInst)
		if err != nil {
			return nil, fmt.Errorf("invalid default instance URL %q: %w", opts.DefaultInstance, err)
		}
		if !policy.Allowed(norm) {
			return nil, fmt.Errorf("default instance %q is not allowed by allowed-instances policy", norm)
		}
		defaultInst = norm
	}

	store := opts.Store
	if store == nil {
		store, err = OpenStore("")
		if err != nil {
			return nil, err
		}
	}

	reqTimeout := opts.RequestTimeout
	if reqTimeout <= 0 {
		reqTimeout = defaultRequestTimeout
	}
	httpClient := newGatewayHTTPClient(opts.HTTPClient, reqTimeout, policy)

	accessTTL := opts.AccessTokenTTL
	if accessTTL <= 0 {
		accessTTL = defaultAccessTokenTTL
	}
	refreshTTL := opts.RefreshTokenTTL
	if refreshTTL <= 0 {
		refreshTTL = defaultRefreshTokenTTL
	}
	idleTTL := opts.IdleRuntimeTTL
	if idleTTL <= 0 {
		idleTTL = defaultIdleRuntimeTTL
	}

	logger := opts.Logger
	if logger == nil {
		stderr := opts.Stderr
		if stderr == nil {
			stderr = os.Stderr
		}
		logger = slog.New(slog.NewTextHandler(stderr, nil))
	}

	g := &Gateway{
		publicURL:       publicURL,
		isHTTPS:         isHTTPS,
		isLoopback:      isLoopback,
		store:           store,
		httpClient:      httpClient,
		requestTimeout:  reqTimeout,
		defaultInstance: defaultInst,
		policy:          policy,
		accessTokenTTL:  accessTTL,
		refreshTokenTTL: refreshTTL,
		idleRuntimeTTL:  idleTTL,
		logger:          logger,
		authTxns:        map[string]pendingAuth{},
		upstream:        map[string]pendingUpstream{},
		authCodes:       map[string]pendingAuthCode{},
		dcrLocks:        map[string]*lockEntry{},
		runtimes:        map[string]*grantRuntime{},
		initLocks:       map[string]*lockEntry{},
	}

	g.buildRoutes()
	return g, nil
}

var errUpstreamPolicyBlocked = errors.New("upstream request blocked by instance policy")

type policyRoundTripper struct {
	base   http.RoundTripper
	policy *InstancePolicy
}

func (p *policyRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("%w: missing request URL", errUpstreamPolicyBlocked)
	}
	if err := p.policy.ValidateUpstreamEndpoint(req.URL.String()); err != nil {
		return nil, fmt.Errorf("%w: %w", errUpstreamPolicyBlocked, err)
	}
	base := p.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req)
}

func newGatewayHTTPClient(base *http.Client, timeout time.Duration, policy *InstancePolicy) *http.Client {
	var client http.Client
	if base != nil {
		client = *base
		if client.Timeout <= 0 {
			client.Timeout = timeout
		}
	} else {
		transport := http.DefaultTransport
		if dt, ok := http.DefaultTransport.(*http.Transport); ok {
			cloned := dt.Clone()
			cloned.MaxIdleConnsPerHost = 32
			transport = cloned
		}
		client = http.Client{
			Timeout:   timeout,
			Transport: transport,
		}
	}

	client.Transport = &policyRoundTripper{
		base:   client.Transport,
		policy: policy,
	}

	prevCheckRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := policy.ValidateUpstreamEndpoint(req.URL.String()); err != nil {
			return fmt.Errorf("blocked upstream redirect: %w: %w", errUpstreamPolicyBlocked, err)
		}
		if prevCheckRedirect != nil {
			return prevCheckRedirect(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return &client
}

// Handler returns the root http.Handler for the gateway.
func (g *Gateway) Handler() http.Handler {
	return g.handler
}

// MCPEndpointURL returns the protected Streamable HTTP MCP resource URL.
func (g *Gateway) MCPEndpointURL() string {
	return g.publicURL + "/mcp"
}

// CallbackURL returns the fixed OAuth 2.1 callback URL registered with upstream Polario instances.
func (g *Gateway) CallbackURL() string {
	return g.publicURL + "/oauth/callback"
}

func (g *Gateway) resourceMetadataURL() string {
	return g.publicURL + "/.well-known/oauth-protected-resource/mcp"
}

func (g *Gateway) buildRoutes() {
	g.mux = http.NewServeMux()

	prmHandler := mcpauth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource:               g.MCPEndpointURL(),
		AuthorizationServers:   []string{g.publicURL},
		ScopesSupported:        []string{auth.ScopeMCPTools},
		BearerMethodsSupported: []string{"header"},
		ResourceName:           upstreamClientName,
	})
	g.mux.Handle("/.well-known/oauth-protected-resource", prmHandler)
	g.mux.Handle("/.well-known/oauth-protected-resource/mcp", prmHandler)

	g.mux.HandleFunc("/.well-known/oauth-authorization-server", g.handleAuthServerMetadata)
	g.mux.HandleFunc("/.well-known/openid-configuration", g.handleAuthServerMetadata)
	g.mux.HandleFunc("/register", g.handleRegister)
	g.mux.HandleFunc("/authorize", g.handleAuthorize)
	g.mux.HandleFunc("/oauth/callback", g.handleUpstreamCallback)
	g.mux.HandleFunc("/token", g.handleToken)
	g.mux.HandleFunc("/revoke", g.handleRevoke)
	g.mux.HandleFunc("/healthz", g.handleHealthz)

	streamable := mcp.NewStreamableHTTPHandler(g.serverForRequest, &mcp.StreamableHTTPOptions{
		Stateless:                  true,
		DisableLocalhostProtection: !g.isLoopback,
		Logger:                     g.logger,
	})

	requireAuth := mcpauth.RequireBearerToken(g.verifyBearerToken, &mcpauth.RequireBearerTokenOptions{
		ResourceMetadataURL: g.resourceMetadataURL(),
		Scopes:              []string{auth.ScopeMCPTools},
	})

	g.mcpHandler = requireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.serveMCP(w, r, streamable)
	}))
	g.mux.Handle("/mcp", g.mcpHandler)
	g.handler = g.withRequestLogging(g.mux)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

func (g *Gateway) withRequestLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		reqID := strings.TrimSpace(r.Header.Get("X-Request-Id"))
		if reqID == "" || len(reqID) > 64 {
			if generated, err := auth.RandomBase64URL(12); err == nil {
				reqID = generated
			}
		}
		if reqID != "" {
			w.Header().Set("X-Request-Id", reqID)
		}

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		level := slog.LevelInfo
		if r.URL.Path == "/healthz" {
			level = slog.LevelDebug
		}
		// Never log query strings (which may carry OAuth codes or state tokens).
		g.logger.Log(r.Context(), level, "http request",
			"request_id", reqID,
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

func (g *Gateway) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":      "ok",
		"mode":        "mcp-gateway",
		"mcpEndpoint": g.MCPEndpointURL(),
	})
}

// Serve starts the HTTP listener on listenAddr and shuts down gracefully when ctx is canceled.
func (g *Gateway) Serve(ctx context.Context, listenAddr string) error {
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("listen on %q: %w", listenAddr, err)
	}

	srv := &http.Server{
		Handler:           g.handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(g.logger.Handler(), slog.LevelWarn),
	}

	g.logger.Info("Polario MCP Gateway listening",
		"addr", ln.Addr().String(),
		"mcp_endpoint", g.MCPEndpointURL(),
		"oauth_callback", g.CallbackURL(),
		"state_file", g.store.Path(),
	)

	errCh := make(chan error, 1)
	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	evictTicker := time.NewTicker(5 * time.Minute)
	defer evictTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			g.logger.Info("shutting down Polario MCP Gateway")
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if shutdownErr := srv.Shutdown(shutdownCtx); shutdownErr != nil {
				g.logger.Warn("HTTP server shutdown error", "err", shutdownErr)
			}
			cancel()
			g.Close()
			g.logger.Info("Polario MCP Gateway stopped")
			return <-errCh
		case serveErr := <-errCh:
			g.Close()
			return serveErr
		case <-evictTicker.C:
			g.pruneExpiredState()
			g.evictIdleRuntimes()
		}
	}
}

// Close shuts down all cached upstream MCP client sessions.
func (g *Gateway) Close() {
	g.runtimeMu.Lock()
	runtimes := g.runtimes
	g.runtimes = map[string]*grantRuntime{}
	g.runtimeMu.Unlock()

	for _, rt := range runtimes {
		rt.close()
	}
}

func (g *Gateway) pruneExpiredState() {
	g.ephemeralMu.Lock()
	g.pruneExpiredLocked(time.Now())
	g.ephemeralMu.Unlock()
}

func (g *Gateway) pruneExpiredLocked(now time.Time) {
	for id, txn := range g.authTxns {
		if now.After(txn.ExpiresAt) {
			delete(g.authTxns, id)
		}
	}
	for id, up := range g.upstream {
		if now.After(up.ExpiresAt) {
			delete(g.upstream, id)
		}
	}
	for id, code := range g.authCodes {
		if now.After(code.ExpiresAt) {
			delete(g.authCodes, id)
		}
	}
}

func normalizePublicURL(raw string) (normalized string, isHTTPS bool, isLoopback bool, err error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", false, false, errors.New("public URL is required (e.g. https://polario-mcp.example.com)")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", false, false, fmt.Errorf("parse public URL %q: %w", raw, err)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Host == "" || parsed.Hostname() == "" {
		return "", false, false, fmt.Errorf("invalid public URL %q", raw)
	}

	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Hostname())
	loopback := host == "localhost" || host == "127.0.0.1" || host == "::1"

	switch scheme {
	case "https":
		isHTTPS = true
	case "http":
		if !loopback {
			return "", false, false, fmt.Errorf("public URL must use https:// for non-loopback host %q", parsed.Hostname())
		}
	default:
		return "", false, false, fmt.Errorf("unsupported public URL scheme %q", parsed.Scheme)
	}

	path := strings.TrimRight(parsed.Path, "/")
	if strings.EqualFold(path, "/mcp") {
		path = ""
	} else if len(path) > 4 && strings.EqualFold(path[len(path)-4:], "/mcp") {
		path = strings.TrimRight(path[:len(path)-4], "/")
	}
	if path != "" {
		return "", false, false, fmt.Errorf("public URL %q must not include a path prefix (use an origin such as %s://%s)", raw, scheme, strings.ToLower(parsed.Host))
	}
	return scheme + "://" + strings.ToLower(parsed.Host), isHTTPS, loopback, nil
}
