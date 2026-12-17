package cli

import (
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/mcpbridge"
	"github.com/plazzag/polario-cli/internal/mcpgateway"
	"github.com/spf13/cobra"
)

const skillURIPrefix = "polario://skills/"

type skillListItem struct {
	Name        string `json:"name"`
	URI         string `json:"uri"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return s
}

func newMCPCmd(app *App) *cobra.Command {
	mcpCmd := &cobra.Command{
		Use:   "mcp",
		Short: "Inspect and invoke Polario MCP instructions, skills, prompts, and tools",
	}

	mcpCmd.AddCommand(
		newMCPInstructionsCmd(app),
		newMCPSkillsCmd(app),
		newMCPPromptsCmd(app),
		newMCPToolsCmd(app),
		newMCPCallCmd(app),
		newMCPServeCmd(app),
	)

	return mcpCmd
}

func newMCPInstructionsCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "instructions",
		Short: "Print MCP server instructions from the initialize handshake",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			callCtx, cancel := app.withTimeout(cmd.Context())
			defer cancel()

			client, _, err := app.ConnectMCP(callCtx)
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()

			instructions := client.Instructions()
			if app.JSONOutput {
				return WriteJSON(app.stdout(), map[string]string{
					"instructions": instructions,
				})
			}
			_, err = fmt.Fprintln(app.stdout(), instructions)
			return err
		},
	}
}

func newMCPSkillsCmd(app *App) *cobra.Command {
	skillsCmd := &cobra.Command{
		Use:   "skills",
		Short: "List and read Polario MCP skill resources",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List available Polario MCP skills",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			callCtx, cancel := app.withTimeout(cmd.Context())
			defer cancel()

			client, _, err := app.ConnectMCP(callCtx)
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()

			skills, err := client.ListSkills(callCtx)
			if err != nil {
				return err
			}

			items := make([]skillListItem, 0, len(skills))
			rows := make([][]string, 0, len(skills))
			for _, r := range skills {
				shortName := strings.TrimPrefix(r.URI, skillURIPrefix)
				items = append(items, skillListItem{
					Name:        shortName,
					URI:         r.URI,
					Title:       r.Title,
					Description: r.Description,
				})
				rows = append(rows, []string{shortName, r.URI, firstLine(r.Description)})
			}

			if app.JSONOutput {
				return WriteJSON(app.stdout(), items)
			}
			return WriteTable(app.stdout(), []string{"NAME", "URI", "DESCRIPTION"}, rows)
		},
	}

	getCmd := &cobra.Command{
		Use:   "get <name>",
		Short: "Read a Polario MCP skill by short name or URI",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			callCtx, cancel := app.withTimeout(cmd.Context())
			defer cancel()

			client, _, err := app.ConnectMCP(callCtx)
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()

			content, err := client.GetSkill(callCtx, args[0])
			if err != nil {
				return err
			}

			if app.JSONOutput {
				return WriteJSON(app.stdout(), map[string]string{
					"name":    args[0],
					"content": content,
				})
			}
			_, err = fmt.Fprintln(app.stdout(), content)
			return err
		},
	}

	skillsCmd.AddCommand(listCmd, getCmd)
	return skillsCmd
}

func newMCPPromptsCmd(app *App) *cobra.Command {
	promptsCmd := &cobra.Command{
		Use:   "prompts",
		Short: "List and render Polario MCP prompts",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List available MCP prompts",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			callCtx, cancel := app.withTimeout(cmd.Context())
			defer cancel()

			client, _, err := app.ConnectMCP(callCtx)
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()

			prompts, err := client.ListPrompts(callCtx)
			if err != nil {
				return err
			}
			if prompts == nil {
				prompts = []*mcp.Prompt{}
			}

			if app.JSONOutput {
				return WriteJSON(app.stdout(), prompts)
			}

			rows := make([][]string, 0, len(prompts))
			for _, p := range prompts {
				var argNames []string
				for _, a := range p.Arguments {
					if a == nil {
						continue
					}
					if a.Required {
						argNames = append(argNames, a.Name+"*")
					} else {
						argNames = append(argNames, a.Name)
					}
				}
				rows = append(rows, []string{p.Name, firstLine(p.Description), strings.Join(argNames, ", ")})
			}
			return WriteTable(app.stdout(), []string{"NAME", "DESCRIPTION", "ARGUMENTS"}, rows)
		},
	}

	var argFlags []string
	getCmd := &cobra.Command{
		Use:   "get <name>",
		Short: "Render an MCP prompt with optional --arg key=value pairs",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			promptArgs := make(map[string]string, len(argFlags))
			for _, entry := range argFlags {
				k, v, ok := strings.Cut(entry, "=")
				k = strings.TrimSpace(k)
				if !ok || k == "" {
					return NewUsageError(fmt.Errorf("invalid --arg %q: expected key=value", entry))
				}
				promptArgs[k] = v
			}

			callCtx, cancel := app.withTimeout(cmd.Context())
			defer cancel()

			client, _, err := app.ConnectMCP(callCtx)
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()

			res, err := client.GetPrompt(callCtx, args[0], promptArgs)
			if err != nil {
				return err
			}

			if app.JSONOutput {
				return WriteJSON(app.stdout(), res)
			}

			if res.Description != "" {
				if _, err := fmt.Fprintf(app.stdout(), "%s\n\n", res.Description); err != nil {
					return err
				}
			}
			for _, msg := range res.Messages {
				if msg == nil {
					continue
				}
				if _, err := fmt.Fprintf(app.stdout(), "[%s]\n", msg.Role); err != nil {
					return err
				}
				if tc, ok := msg.Content.(*mcp.TextContent); ok && tc != nil {
					if _, err := fmt.Fprintf(app.stdout(), "%s\n\n", tc.Text); err != nil {
						return err
					}
				} else if msg.Content != nil {
					if err := WriteJSON(app.stdout(), msg.Content); err != nil {
						return err
					}
				}
			}
			return nil
		},
	}
	getCmd.Flags().StringArrayVar(&argFlags, "arg", nil, "Prompt argument in key=value format (repeatable)")

	promptsCmd.AddCommand(listCmd, getCmd)
	return promptsCmd
}

func newMCPToolsCmd(app *App) *cobra.Command {
	toolsCmd := &cobra.Command{
		Use:   "tools",
		Short: "List and inspect Polario MCP tools",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List all available MCP tools",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			callCtx, cancel := app.withTimeout(cmd.Context())
			defer cancel()

			client, _, err := app.ConnectMCP(callCtx)
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()

			tools, err := client.ListTools(callCtx)
			if err != nil {
				return err
			}
			if tools == nil {
				tools = []*mcp.Tool{}
			}

			if app.JSONOutput {
				return WriteJSON(app.stdout(), tools)
			}

			rows := make([][]string, 0, len(tools))
			for _, t := range tools {
				rows = append(rows, []string{t.Name, firstLine(t.Description)})
			}
			return WriteTable(app.stdout(), []string{"NAME", "DESCRIPTION"}, rows)
		},
	}

	describeCmd := &cobra.Command{
		Use:   "describe <name>",
		Short: "Print the full JSON schema for a specific MCP tool",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			callCtx, cancel := app.withTimeout(cmd.Context())
			defer cancel()

			client, _, err := app.ConnectMCP(callCtx)
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()

			tool, err := client.DescribeTool(callCtx, args[0])
			if err != nil {
				return err
			}

			return WriteJSON(app.stdout(), tool)
		},
	}

	toolsCmd.AddCommand(listCmd, describeCmd)
	return toolsCmd
}

func newMCPCallCmd(app *App) *cobra.Command {
	var (
		dataFlag string
		fileFlag string
		raw      bool
		envelope bool
	)

	cmd := &cobra.Command{
		Use:   "call <tool-name>",
		Short: "Invoke any Polario MCP tool with JSON input",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := app.ReadJSONObject(dataFlag, fileFlag)
			if err != nil {
				return err
			}
			return app.CallMCPTool(cmd.Context(), args[0], payload, raw, envelope)
		},
	}

	cmd.Flags().StringVar(&dataFlag, "data", "", "JSON object payload")
	cmd.Flags().StringVar(&fileFlag, "file", "", "Path to JSON object file (use - for stdin)")
	cmd.Flags().BoolVar(&raw, "raw", false, "Send JSON payload as-is without auto-wrapping in {\"data\": ...}")
	cmd.Flags().BoolVar(&envelope, "envelope", false, "Print the full MCP CallToolResult JSON envelope")

	return cmd
}

func envBool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

type httpGatewayFlags struct {
	listenAddr       string
	publicURL        string
	defaultInstance  string
	allowedInstances []string
	stateFile        string
}

func newMCPServeCmd(app *App) *cobra.Command {
	var (
		httpFlags httpGatewayFlags

		noAutoConnect bool
		noBrowser     bool
		callbackAddr  string
		redirectURI   string
		loginTimeout  time.Duration
	)

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run as a Streamable HTTP MCP gateway (--http) or stdio MCP bridge",
		Long: `Run polario as either:
  - A Streamable HTTP MCP gateway + OAuth 2.1 broker (--http) for web/remote MCP
    clients such as LibreChat, letting each user choose any Polario instance URL
    in the browser and authenticate via Polario SSO.
  - A local stdio MCP bridge (default, without --http) for desktop MCP hosts.`,
		Example: `  # Local Streamable HTTP MCP gateway (auto-derives --public-url on loopback)
  polario mcp serve --http 127.0.0.1:8080

  # Production Streamable HTTP MCP gateway behind TLS reverse proxy
  polario mcp serve --http :8080 --public-url https://polario-mcp.example.com --allowed-instances '*.polario.de'

  # Local stdio MCP bridge
  polario mcp serve`,
		Args: wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			listenAddr := firstNonEmpty(httpFlags.listenAddr, os.Getenv("POLARIO_MCP_HTTP_ADDR"))
			if listenAddr != "" {
				for _, flagName := range []string{"no-autoconnect", "no-browser", "callback-addr", "redirect-uri", "login-timeout"} {
					if cmd.Flags().Changed(flagName) {
						return NewUsageError(fmt.Errorf("--%s is only valid in stdio mode (without --http)", flagName))
					}
				}
				httpFlags.listenAddr = listenAddr
				return runMCPHTTPGateway(cmd, app, httpFlags)
			}

			for _, flagName := range []string{"public-url", "default-instance", "allowed-instances", "state-file"} {
				if cmd.Flags().Changed(flagName) {
					return NewUsageError(fmt.Errorf("--%s requires --http (or POLARIO_MCP_HTTP_ADDR)", flagName))
				}
			}

			if loginTimeout <= 0 {
				return NewUsageError(fmt.Errorf("--login-timeout must be greater than 0"))
			}

			store, err := app.Store()
			if err != nil {
				return err
			}

			bridge := mcpbridge.New(mcpbridge.Options{
				Store:          store,
				RequestTimeout: app.effectiveTimeout(),
				LoginTimeout:   loginTimeout,
				NoAutoConnect:  noAutoConnect || envBool("POLARIO_MCP_NO_AUTOCONNECT"),
				NoBrowser:      noBrowser || envBool("POLARIO_NO_BROWSER"),
				CallbackAddr:   firstNonEmpty(callbackAddr, os.Getenv("POLARIO_OAUTH_CALLBACK_ADDR")),
				RedirectURI:    firstNonEmpty(redirectURI, os.Getenv("POLARIO_OAUTH_REDIRECT_URI")),
				Stderr:         app.stderr(),
			})

			ctx := cmd.Context()
			bridge.TryAutoConnect(ctx, app.ProfileFlag)

			return bridge.Run(ctx, &mcp.StdioTransport{})
		},
	}

	cmd.Flags().StringVar(&httpFlags.listenAddr, "http", "", "HTTP mode: listen address for Streamable HTTP MCP gateway + OAuth 2.1 broker, e.g. 127.0.0.1:8080 or :8080 (env: POLARIO_MCP_HTTP_ADDR)")
	cmd.Flags().StringVar(&httpFlags.publicURL, "public-url", "", "HTTP mode: external origin URL of the gateway, e.g. https://polario-mcp.example.com (auto-derived for loopback --http; env: POLARIO_MCP_PUBLIC_URL)")
	cmd.Flags().StringVar(&httpFlags.defaultInstance, "default-instance", "", "HTTP mode: optional default Polario instance URL pre-filled on the OAuth browser login page (env: POLARIO_MCP_DEFAULT_INSTANCE)")
	cmd.Flags().StringSliceVar(&httpFlags.allowedInstances, "allowed-instances", nil, "HTTP mode: optional comma-separated allowlist of Polario hostnames, wildcards (*.polario.de), or URLs (env: POLARIO_MCP_ALLOWED_INSTANCES)")
	cmd.Flags().StringVar(&httpFlags.stateFile, "state-file", "", "HTTP mode: state file path for gateway OAuth clients and sessions, default <UserConfigDir>/polario-cli/gateway-state.json (env: POLARIO_MCP_STATE_FILE)")

	cmd.Flags().BoolVar(&noAutoConnect, "no-autoconnect", false, "Stdio mode: do not auto-connect to a saved profile on startup (env: POLARIO_MCP_NO_AUTOCONNECT)")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "Stdio mode: do not launch a local browser during in-chat OAuth2 login (env: POLARIO_NO_BROWSER)")
	cmd.Flags().StringVar(&callbackAddr, "callback-addr", "", "Stdio mode: bind address for the OAuth2 callback listener, default 127.0.0.1:0 (env: POLARIO_OAUTH_CALLBACK_ADDR)")
	cmd.Flags().StringVar(&redirectURI, "redirect-uri", "", "Stdio mode: override OAuth2 redirect URI registered via DCR (env: POLARIO_OAUTH_REDIRECT_URI)")
	cmd.Flags().DurationVar(&loginTimeout, "login-timeout", defaultLoginTimeout, "Stdio mode: timeout duration for an in-chat OAuth2 login flow")

	return cmd
}

func runMCPHTTPGateway(cmd *cobra.Command, app *App, flags httpGatewayFlags) error {
	resolvedPublicURL := firstNonEmpty(flags.publicURL, os.Getenv("POLARIO_MCP_PUBLIC_URL"))
	if resolvedPublicURL == "" {
		derived, err := deriveLoopbackPublicURL(flags.listenAddr)
		if err != nil {
			return NewUsageError(fmt.Errorf("--public-url (or POLARIO_MCP_PUBLIC_URL) is required when --http listens on %q (or use a loopback address like 127.0.0.1:8080 for local testing): %w", flags.listenAddr, err))
		}
		resolvedPublicURL = derived
	}

	resolvedAllowed := flags.allowedInstances
	if len(resolvedAllowed) == 0 {
		if envAllowed := strings.TrimSpace(os.Getenv("POLARIO_MCP_ALLOWED_INSTANCES")); envAllowed != "" {
			resolvedAllowed = []string{envAllowed}
		}
	}

	resolvedStatePath := strings.TrimSpace(flags.stateFile)
	if resolvedStatePath == "" {
		var err error
		resolvedStatePath, err = mcpgateway.DefaultStatePath()
		if err != nil {
			return err
		}
	}

	store, err := mcpgateway.OpenStore(resolvedStatePath)
	if err != nil {
		return err
	}

	gw, err := mcpgateway.New(mcpgateway.Options{
		PublicURL:        resolvedPublicURL,
		Store:            store,
		RequestTimeout:   app.effectiveTimeout(),
		DefaultInstance:  firstNonEmpty(flags.defaultInstance, os.Getenv("POLARIO_MCP_DEFAULT_INSTANCE")),
		AllowedInstances: resolvedAllowed,
		Stderr:           app.stderr(),
	})
	if err != nil {
		return NewUsageError(err)
	}

	return gw.Serve(cmd.Context(), flags.listenAddr)
}

func deriveLoopbackPublicURL(listenAddr string) (string, error) {
	host, port, err := net.SplitHostPort(strings.TrimSpace(listenAddr))
	if err != nil {
		return "", err
	}
	if port == "" || port == "0" {
		return "", fmt.Errorf("a fixed port is required to derive a public URL")
	}
	lowerHost := strings.ToLower(strings.TrimSpace(host))
	switch lowerHost {
	case "localhost", "127.0.0.1":
		return fmt.Sprintf("http://%s:%s", lowerHost, port), nil
	case "::1":
		return fmt.Sprintf("http://[::1]:%s", port), nil
	default:
		return "", fmt.Errorf("cannot derive public URL from non-loopback address %q", listenAddr)
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
