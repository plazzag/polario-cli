package cli

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
	"github.com/plazzag/polario-cli/internal/mcpclient"
	"github.com/plazzag/polario-cli/internal/rest"
	"github.com/spf13/cobra"
)

const defaultLoginTimeout = 5 * time.Minute

type loginResultView struct {
	Profile     string `json:"profile"`
	InstanceURL string `json:"instanceUrl"`
	ExpiresAt   string `json:"expiresAt"`
	Active      bool   `json:"active"`
}

type statusView struct {
	Profile     string `json:"profile"`
	InstanceURL string `json:"instanceUrl"`
	ExpiresAt   string `json:"expiresAt"`
	MCPServer   string `json:"mcpServer,omitempty"`
	MCPVersion  string `json:"mcpVersion,omitempty"`
}

type profileListItem struct {
	Name        string `json:"name"`
	InstanceURL string `json:"instanceUrl"`
	ExpiresAt   string `json:"expiresAt"`
	Active      bool   `json:"active"`
}

func formatUnixExpiry(expiresAt int64) string {
	if expiresAt <= 0 {
		return "unknown"
	}
	return time.Unix(expiresAt, 0).UTC().Format(time.RFC3339)
}

func newLoginCmd(app *App) *cobra.Command {
	var (
		nameFlag     string
		noBrowser    bool
		loginTimeout time.Duration
	)

	cmd := &cobra.Command{
		Use:   "login <instance-url>",
		Short: "Authenticate against a Polario instance via OAuth 2.1 + PKCE browser SSO",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if loginTimeout <= 0 {
				return NewUsageError(fmt.Errorf("--timeout must be greater than 0"))
			}

			normalizedURL, err := config.NormalizeInstanceURL(args[0])
			if err != nil {
				return NewUsageError(err)
			}

			profileName := strings.TrimSpace(nameFlag)
			if profileName == "" {
				profileName = config.DefaultProfileName(normalizedURL)
			}

			opts := auth.LoginOptions{
				NoBrowser: noBrowser,
				Timeout:   loginTimeout,
				OnAuthURL: func(rawURL string) {
					if noBrowser {
						_, _ = fmt.Fprintf(app.stderr(), "Open the following URL in your browser to sign in (SSO supported):\n  %s\nWaiting for OAuth callback...\n", rawURL)
					} else {
						_, _ = fmt.Fprintf(app.stderr(), "Opening browser for Polario OAuth 2.1 login (SSO supported)...\nIf the browser does not open automatically, visit:\n  %s\nWaiting for OAuth callback...\n", rawURL)
					}
				},
			}

			disc, clientID, tok, err := auth.Login(cmd.Context(), nil, normalizedURL, opts)
			if err != nil {
				return err
			}

			scope := strings.TrimSpace(tok.Scope)
			if scope == "" {
				scope = disc.Scope
			}

			profile := config.Profile{
				AccessToken:           tok.AccessToken,
				AuthorizationEndpoint: disc.AuthorizationEndpoint,
				ClientID:              clientID,
				ExpiresAt:             tok.ExpiresAt,
				InstanceURL:           normalizedURL,
				Issuer:                disc.Issuer,
				Name:                  profileName,
				RefreshToken:          tok.RefreshToken,
				RegistrationEndpoint:  disc.RegistrationEndpoint,
				Resource:              disc.Resource,
				Scope:                 scope,
				TokenEndpoint:         disc.TokenEndpoint,
			}

			store, err := app.Store()
			if err != nil {
				return err
			}
			if err := store.UpsertProfile(profile, true); err != nil {
				return err
			}

			view := loginResultView{
				Profile:     profile.Name,
				InstanceURL: profile.InstanceURL,
				ExpiresAt:   formatUnixExpiry(profile.ExpiresAt),
				Active:      true,
			}

			if app.JSONOutput {
				return WriteJSON(app.stdout(), view)
			}

			return WriteTable(app.stdout(), []string{"FIELD", "VALUE"}, [][]string{
				{"Profile", view.Profile},
				{"Instance", view.InstanceURL},
				{"Expires At", view.ExpiresAt},
				{"Active", "true"},
			})
		},
	}

	cmd.Flags().StringVar(&nameFlag, "name", "", "Profile name (default: derived from instance host)")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "Print authorization URL without opening a browser")
	cmd.Flags().DurationVar(&loginTimeout, "timeout", defaultLoginTimeout, "Login flow timeout duration")

	return cmd
}

func newStatusCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Verify active profile authentication and MCP server connectivity",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			callCtx, cancel := app.withTimeout(cmd.Context())
			defer cancel()

			client, profile, err := app.ConnectMCP(callCtx)
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()

			view := statusView{
				Profile:     profile.Name,
				InstanceURL: profile.InstanceURL,
				ExpiresAt:   formatUnixExpiry(profile.ExpiresAt),
			}
			if info := client.ServerInfo(); info != nil {
				view.MCPServer = info.Name
				view.MCPVersion = info.Version
			}

			if app.JSONOutput {
				return WriteJSON(app.stdout(), view)
			}

			rows := [][]string{
				{"Profile", view.Profile},
				{"Instance", view.InstanceURL},
				{"Expires At", view.ExpiresAt},
			}
			if view.MCPServer != "" {
				rows = append(rows, []string{"MCP Server", view.MCPServer})
			}
			if view.MCPVersion != "" {
				rows = append(rows, []string{"MCP Version", view.MCPVersion})
			}
			return WriteTable(app.stdout(), []string{"FIELD", "VALUE"}, rows)
		},
	}
}

func newLogoutCmd(app *App) *cobra.Command {
	var revoke bool

	cmd := &cobra.Command{
		Use:   "logout",
		Short: "Remove local credentials for the active profile",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			store, err := app.Store()
			if err != nil {
				return err
			}

			profile, err := store.ResolveProfile(app.ProfileFlag)
			if err != nil {
				return err
			}

			revoked := false
			if revoke {
				callCtx, cancel := app.withTimeout(cmd.Context())
				defer cancel()

				httpClient := &http.Client{Timeout: app.effectiveTimeout()}
				tokens := mcpclient.NewTokenManager(store, profile, httpClient)
				restClient := rest.NewClient(tokens, httpClient)
				if err := restClient.Logout(callCtx); err != nil {
					_, _ = fmt.Fprintf(app.stderr(), "Warning: remote session revocation failed: %v\n", err)
				} else {
					revoked = true
				}
			}

			if err := store.DeleteProfile(profile.Name); err != nil {
				return err
			}

			if app.JSONOutput {
				return WriteJSON(app.stdout(), map[string]any{
					"profile":     profile.Name,
					"instanceUrl": profile.InstanceURL,
					"revoked":     revoked,
				})
			}

			_, err = fmt.Fprintf(app.stdout(), "Logged out profile %q (%s)\n", profile.Name, profile.InstanceURL)
			return err
		},
	}

	cmd.Flags().BoolVar(&revoke, "revoke", false, "Revoke the remote Polario session before deleting local credentials")
	return cmd
}

func newProfilesCmd(app *App) *cobra.Command {
	profilesCmd := &cobra.Command{
		Use:   "profiles",
		Short: "Manage stored Polario instance profiles",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List all stored profiles",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(_ *cobra.Command, _ []string) error {
			store, err := app.Store()
			if err != nil {
				return err
			}

			cfg, err := store.Load()
			if err != nil {
				return err
			}

			names := make([]string, 0, len(cfg.Profiles))
			for name := range cfg.Profiles {
				names = append(names, name)
			}
			sort.Strings(names)

			items := make([]profileListItem, 0, len(names))
			rows := make([][]string, 0, len(names))
			for _, name := range names {
				p := cfg.Profiles[name]
				active := name == cfg.ActiveProfile
				exp := formatUnixExpiry(p.ExpiresAt)
				items = append(items, profileListItem{
					Name:        p.Name,
					InstanceURL: p.InstanceURL,
					ExpiresAt:   exp,
					Active:      active,
				})
				marker := ""
				if active {
					marker = "*"
				}
				rows = append(rows, []string{marker, p.Name, p.InstanceURL, exp})
			}

			if app.JSONOutput {
				return WriteJSON(app.stdout(), items)
			}
			return WriteTable(app.stdout(), []string{"ACTIVE", "PROFILE", "INSTANCE", "EXPIRES AT"}, rows)
		},
	}

	useCmd := &cobra.Command{
		Use:   "use <name>",
		Short: "Switch the active profile",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(_ *cobra.Command, args []string) error {
			store, err := app.Store()
			if err != nil {
				return err
			}
			if err := store.SetActive(args[0]); err != nil {
				return err
			}
			if app.JSONOutput {
				return WriteJSON(app.stdout(), map[string]any{
					"activeProfile": args[0],
				})
			}
			_, err = fmt.Fprintf(app.stdout(), "Active profile set to %q\n", args[0])
			return err
		},
	}

	removeCmd := &cobra.Command{
		Use:   "remove <name>",
		Short: "Delete a stored profile",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(_ *cobra.Command, args []string) error {
			store, err := app.Store()
			if err != nil {
				return err
			}
			if err := store.DeleteProfile(args[0]); err != nil {
				return err
			}
			if app.JSONOutput {
				return WriteJSON(app.stdout(), map[string]any{
					"removed": args[0],
				})
			}
			_, err = fmt.Fprintf(app.stdout(), "Removed profile %q\n", args[0])
			return err
		},
	}

	profilesCmd.AddCommand(listCmd, useCmd, removeCmd)
	return profilesCmd
}
