package cli

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/mcpbridge"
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

func newMCPServeCmd(app *App) *cobra.Command {
	var (
		noAutoConnect bool
		noBrowser     bool
		callbackAddr  string
		redirectURI   string
		loginTimeout  time.Duration
	)

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run as an stdio MCP server with in-chat environment selection and OAuth 2.1 login",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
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

	cmd.Flags().BoolVar(&noAutoConnect, "no-autoconnect", false, "Do not auto-connect to a saved profile on startup; require defining the Polario environment in chat first (env: POLARIO_MCP_NO_AUTOCONNECT)")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "Do not launch a local browser during in-chat OAuth2 login; only return the authorization URL (env: POLARIO_NO_BROWSER)")
	cmd.Flags().StringVar(&callbackAddr, "callback-addr", "", "Bind address for the OAuth2 callback listener, default 127.0.0.1:0 (env: POLARIO_OAUTH_CALLBACK_ADDR)")
	cmd.Flags().StringVar(&redirectURI, "redirect-uri", "", "Override OAuth2 redirect URI registered via DCR, e.g. for Docker port forwarding (env: POLARIO_OAUTH_REDIRECT_URI)")
	cmd.Flags().DurationVar(&loginTimeout, "login-timeout", defaultLoginTimeout, "Timeout duration for an in-chat OAuth2 login flow")

	return cmd
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
