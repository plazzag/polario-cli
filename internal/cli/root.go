// Package cli implements the Cobra command hierarchy and I/O contract for the polario CLI.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/config"
	"github.com/plazzag/polario-cli/internal/mcpclient"
	"github.com/plazzag/polario-cli/internal/rest"
	"github.com/spf13/cobra"
)

const defaultRequestTimeout = 30 * time.Second

// App holds global CLI configuration, I/O streams, and shared client helpers
// reused across all Polario CLI commands.
type App struct {
	ProfileFlag string
	JSONOutput  bool
	Timeout     time.Duration // default 30s
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
}

// NewApp returns an App configured with standard OS streams and default timeout.
func NewApp() *App {
	return &App{
		Timeout: defaultRequestTimeout,
		Stdin:   os.Stdin,
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
	}
}

// Store returns the default profile credential store.
func (a *App) Store() (*config.Store, error) {
	return config.DefaultStore()
}

// ConnectMCP resolves the active profile and establishes an auto-refreshing
// stateless Streamable HTTP MCP client session.
func (a *App) ConnectMCP(ctx context.Context) (*mcpclient.Client, config.Profile, error) {
	store, err := a.Store()
	if err != nil {
		return nil, config.Profile{}, err
	}

	profile, err := store.ResolveProfile(a.ProfileFlag)
	if err != nil {
		return nil, config.Profile{}, err
	}

	client, err := mcpclient.Connect(ctx, store, profile, a.effectiveTimeout())
	if err != nil {
		return nil, config.Profile{}, err
	}

	return client, client.TokenManager().Profile(), nil
}

// NewRESTClient resolves the active profile and constructs a direct REST client
// backed by an auto-refreshing TokenManager.
func (a *App) NewRESTClient(_ context.Context) (*rest.Client, config.Profile, error) {
	store, err := a.Store()
	if err != nil {
		return nil, config.Profile{}, err
	}

	profile, err := store.ResolveProfile(a.ProfileFlag)
	if err != nil {
		return nil, config.Profile{}, err
	}

	httpClient := &http.Client{Timeout: a.effectiveTimeout()}
	tokens := mcpclient.NewTokenManager(store, profile, httpClient)
	return rest.NewClient(tokens, httpClient), profile, nil
}

// ReadJSONObject reads a JSON object from --data, --file ("-" for stdin), or
// non-TTY stdin. Returns an empty map when no input is provided on a TTY.
func (a *App) ReadJSONObject(dataFlag string, fileFlag string) (map[string]any, error) {
	hasData := strings.TrimSpace(dataFlag) != ""
	hasFile := strings.TrimSpace(fileFlag) != ""
	if hasData && hasFile {
		return nil, NewUsageError(errors.New("--data and --file cannot be used together"))
	}

	var raw []byte
	var err error

	switch {
	case hasData:
		raw = []byte(dataFlag)
	case hasFile:
		if fileFlag == "-" {
			raw, err = io.ReadAll(a.stdin())
			if err != nil {
				return nil, fmt.Errorf("read JSON from stdin: %w", err)
			}
		} else {
			raw, err = os.ReadFile(fileFlag)
			if err != nil {
				return nil, fmt.Errorf("read JSON file %q: %w", fileFlag, err)
			}
		}
	default:
		if isTTY(a.stdin()) {
			return map[string]any{}, nil
		}
		raw, err = io.ReadAll(a.stdin())
		if err != nil {
			return nil, fmt.Errorf("read JSON from stdin: %w", err)
		}
	}

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]any{}, nil
	}

	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, NewUsageError(fmt.Errorf("invalid JSON object: %w", err))
	}
	if obj == nil {
		return nil, NewUsageError(errors.New("JSON input must be an object, not null"))
	}

	return obj, nil
}

// PrintToolResult writes an MCP tool result to stdout and returns a DomainError
// when res.IsError is true.
func (a *App) PrintToolResult(res *mcp.CallToolResult, envelope bool) error {
	if res == nil {
		return nil
	}

	var writeErr error
	switch {
	case envelope:
		writeErr = WriteJSON(a.stdout(), res)
	case res.StructuredContent != nil:
		writeErr = WriteJSON(a.stdout(), res.StructuredContent)
	default:
		texts := extractTextContent(res.Content)
		switch {
		case len(texts) > 0:
			joined := strings.Join(texts, "\n")
			trimmed := strings.TrimSpace(joined)
			switch {
			case json.Valid([]byte(trimmed)):
				var parsed any
				if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
					writeErr = WriteJSON(a.stdout(), parsed)
				} else {
					_, writeErr = fmt.Fprintln(a.stdout(), joined)
				}
			case a.JSONOutput:
				writeErr = WriteJSON(a.stdout(), map[string]any{"text": joined})
			default:
				_, writeErr = fmt.Fprintln(a.stdout(), joined)
			}
		case len(res.Content) > 0:
			writeErr = WriteJSON(a.stdout(), res.Content)
		case a.JSONOutput:
			writeErr = WriteJSON(a.stdout(), map[string]any{})
		}
	}

	if writeErr != nil {
		return writeErr
	}

	if res.IsError {
		return NewDomainError(toolResultError(res))
	}
	return nil
}

// CallMCPTool connects to MCP, invokes toolName with data (auto-wrapping in
// {"data": ...} unless raw is true or "data" is already present), and prints
// the tool result.
func (a *App) CallMCPTool(ctx context.Context, toolName string, data any, raw bool, envelope bool) error {
	callCtx, cancel := a.withTimeout(ctx)
	defer cancel()

	client, _, err := a.ConnectMCP(callCtx)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	var args map[string]any
	switch v := data.(type) {
	case nil:
		if raw {
			args = map[string]any{}
		} else {
			args = map[string]any{"data": map[string]any{}}
		}
	case map[string]any:
		if raw {
			args = v
		} else if _, hasData := v["data"]; hasData {
			args = v
		} else {
			args = map[string]any{"data": v}
		}
	default:
		if raw {
			return NewUsageError(fmt.Errorf("raw MCP tool arguments must be a JSON object, got %T", data))
		}
		args = map[string]any{"data": v}
	}

	res, err := client.CallTool(callCtx, toolName, args)
	if err != nil {
		return err
	}

	return a.PrintToolResult(res, envelope)
}

func (a *App) effectiveTimeout() time.Duration {
	if a.Timeout <= 0 {
		return defaultRequestTimeout
	}
	return a.Timeout
}

func (a *App) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, a.effectiveTimeout())
}

func (a *App) stdin() io.Reader {
	if a.Stdin == nil {
		return os.Stdin
	}
	return a.Stdin
}

func (a *App) stdout() io.Writer {
	if a.Stdout == nil {
		return os.Stdout
	}
	return a.Stdout
}

func (a *App) stderr() io.Writer {
	if a.Stderr == nil {
		return os.Stderr
	}
	return a.Stderr
}

func isTTY(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func extractTextContent(contents []mcp.Content) []string {
	var texts []string
	for _, c := range contents {
		if tc, ok := c.(*mcp.TextContent); ok && tc != nil && tc.Text != "" {
			texts = append(texts, tc.Text)
		}
	}
	return texts
}

func toolResultError(res *mcp.CallToolResult) error {
	if res == nil {
		return errors.New("MCP tool returned an error")
	}
	if texts := extractTextContent(res.Content); len(texts) > 0 {
		msg := strings.TrimSpace(strings.Join(texts, "\n"))
		if msg != "" {
			return errors.New(msg)
		}
	}
	if err := res.GetError(); err != nil {
		return err
	}
	return errors.New("MCP tool returned an error")
}

func wrapArgs(fn cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := fn(cmd, args); err != nil {
			return NewUsageError(err)
		}
		return nil
	}
}

// NewRootCmd creates the root Cobra command for the Polario CLI.
func NewRootCmd() *cobra.Command {
	return NewRootCmdWithApp(NewApp())
}

// NewRootCmdWithApp creates the root Cobra command wired to the provided App.
func NewRootCmdWithApp(app *App) *cobra.Command {
	if app == nil {
		app = NewApp()
	}

	rootCmd := &cobra.Command{
		Use:           "polario",
		Short:         "CLI for managing Polario instances via MCP and REST",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(_ *cobra.Command, _ []string) error {
			if app.Timeout <= 0 {
				return NewUsageError(errors.New("--timeout must be greater than 0"))
			}
			return nil
		},
	}

	rootCmd.SetIn(app.stdin())
	rootCmd.SetOut(app.stdout())
	rootCmd.SetErr(app.stderr())
	rootCmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return NewUsageError(err)
	})

	rootCmd.PersistentFlags().StringVar(&app.ProfileFlag, "profile", "", "Profile name override (default: POLARIO_PROFILE or active profile)")
	rootCmd.PersistentFlags().BoolVar(&app.JSONOutput, "json", false, "Force JSON output on stdout")
	rootCmd.PersistentFlags().DurationVar(&app.Timeout, "timeout", defaultRequestTimeout, "Request timeout duration")

	rootCmd.AddCommand(
		newLoginCmd(app),
		newStatusCmd(app),
		newLogoutCmd(app),
		newProfilesCmd(app),
		newVersionCmd(app),
		newAIGuideCmd(app),
		newMCPCmd(app),
		newAPICmd(app),
		newSwaggerCmd(app),
		newProjectsCmd(app),
		newConfigCmd(app),
		newSchemesCmd(app),
		newAccountsCmd(app),
		newGroupsCmd(app),
		newCalendarsCmd(app),
		newDirectoriesCmd(app),
		newKeywordsCmd(app),
		newLocationsCmd(app),
		newObjectsCmd(app),
		newMediaCmd(app),
	)

	return rootCmd
}

// Execute runs the root CLI command and returns the process exit code.
func Execute(ctx context.Context) int {
	cmd := NewRootCmd()
	if err := cmd.ExecuteContext(ctx); err != nil {
		if strings.HasPrefix(err.Error(), "unknown command ") {
			err = NewUsageError(err)
		}
		_, _ = fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return ExitCodeForError(err)
	}
	return ExitOK
}
