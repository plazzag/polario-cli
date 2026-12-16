package cli

import (
	"fmt"

	"github.com/plazzag/polario-cli/internal/version"
	"github.com/spf13/cobra"
)

const aiGuideText = `# Polario CLI — AI Agent Quickstart

## 1. Check Authentication
  polario status --json
  # If exit code 3 (not logged in / expired), ask the user to run:
  polario login https://<instance-host>

## 2. Discover Server Rules, Skills & Tools
  polario mcp instructions                 # Global Polario MCP operating rules
  polario mcp skills list                  # Available domain skill guides
  polario mcp skills get <name>            # Read a skill before mutating complex resources
  polario mcp tools list --json            # Full tool catalog
  polario mcp tools describe <tool-name>   # Exact JSON input/output schema

## 3. Universal MCP & REST Access
  polario mcp call <tool> --data '{"id":"..."}'   # Auto-wraps {"data": ...} unless --raw
  polario mcp call <tool> --file payload.json     # Or --file - / piped stdin
  polario api GET /api/project/admin              # JSON REST via MCP call_polario_api
  polario api POST /api/media/admin --multipart file=@./logo.png --multipart name=Logo
  polario swagger [filter]                        # Inspect REST routes (case-insensitive filter)

## 4. High-Level Domain Commands & Bulk Operations
  # Domain groups: projects, config, schemes, accounts, groups,
  #                calendars, directories, keywords, locations, objects, media
  # Bulk inputs support --file (.json array / .jsonl), --csv (header-mapped), and --stdin.
  # Large batches auto-chunk into 100-item requests with stderr progress and JSON summary on stdout.
  polario media upload ./image.png --project <project-id>

## 5. Strict I/O Contract & Exit Codes
  stdout : Strictly machine-readable data (use --json for guaranteed JSON)
  stderr : Progress, login URLs, warnings, and error messages

  Exit 0 : Success
  Exit 1 : Runtime / network error
  Exit 2 : Usage / argument / invalid JSON error
  Exit 3 : Authentication required or expired (run polario login)
  Exit 4 : MCP tool error (isError: true) or HTTP 4xx domain error
`

func newVersionCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print build version information",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(_ *cobra.Command, _ []string) error {
			if app.JSONOutput {
				return WriteJSON(app.stdout(), map[string]string{
					"version": version.Version,
					"commit":  version.Commit,
					"date":    version.Date,
				})
			}
			_, err := fmt.Fprintln(app.stdout(), version.String())
			return err
		},
	}
}

func newAIGuideCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "ai-guide",
		Short: "Print a concise quickstart guide for AI agents",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(_ *cobra.Command, _ []string) error {
			if app.JSONOutput {
				return WriteJSON(app.stdout(), map[string]string{
					"guide": aiGuideText,
				})
			}
			_, err := fmt.Fprint(app.stdout(), aiGuideText)
			return err
		},
	}
}
