package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

var validConfigSections = []string{
	"account",
	"customCss",
	"design",
	"features",
	"legal",
	"media",
	"notification",
	"security",
}

func resolveConfigSections(requested []string) ([]string, error) {
	if len(requested) == 0 {
		out := make([]string, len(validConfigSections))
		copy(out, validConfigSections)
		return out, nil
	}

	seen := make(map[string]struct{}, len(requested))
	resolved := make([]string, 0, len(requested))
	for _, raw := range requested {
		section := strings.TrimSpace(raw)
		if section == "" {
			continue
		}
		if !slices.Contains(validConfigSections, section) {
			return nil, NewUsageError(fmt.Errorf(
				"invalid configuration section %q (allowed: %s)",
				section,
				strings.Join(validConfigSections, ", "),
			))
		}
		if _, dup := seen[section]; dup {
			continue
		}
		seen[section] = struct{}{}
		resolved = append(resolved, section)
	}

	if len(resolved) == 0 {
		return nil, NewUsageError(fmt.Errorf(
			"--sections must include at least one section (allowed: %s)",
			strings.Join(validConfigSections, ", "),
		))
	}

	return resolved, nil
}

func newConfigCmd(app *App) *cobra.Command {
	configCmd := &cobra.Command{
		Use:   "config",
		Short: "Inspect and update global Polario instance configuration",
	}

	var sections []string
	getCmd := &cobra.Command{
		Use:   "get",
		Short: "Get global Polario configuration sections",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			resolved, err := resolveConfigSections(sections)
			if err != nil {
				return err
			}
			return app.CallMCPTool(cmd.Context(), "get_configuration", map[string]any{
				"sections": resolved,
			}, false, false)
		},
	}
	getCmd.Flags().StringSliceVar(
		&sections,
		"sections",
		nil,
		"Configuration sections to fetch (comma-separated or repeatable; default: all sections)",
	)

	var (
		dataFlag string
		fileFlag string
	)
	updateCmd := &cobra.Command{
		Use:   "update",
		Short: "Update global Polario configuration",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			payload, err := app.ReadJSONObject(dataFlag, fileFlag)
			if err != nil {
				return err
			}
			return app.CallMCPTool(cmd.Context(), "update_configuration", payload, false, false)
		},
	}
	updateCmd.Flags().StringVar(&dataFlag, "data", "", "JSON object payload")
	updateCmd.Flags().StringVar(&fileFlag, "file", "", "Path to JSON object file (use - for stdin)")

	configCmd.AddCommand(getCmd, updateCmd)
	return configCmd
}

func newSchemesCmd(app *App) *cobra.Command {
	schemesCmd := &cobra.Command{
		Use:   "schemes",
		Short: "Manage Polario color schemes",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List all color schemes",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return callListObjects(cmd.Context(), app, "Scheme", "")
		},
	}

	getCmd := &cobra.Command{
		Use:   "get <id>",
		Short: "Get a color scheme by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callGetObject(cmd.Context(), app, "Scheme", args[0])
		},
	}

	var (
		createData string
		createFile string
	)
	createCmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new color scheme",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			payload, err := app.ReadJSONObject(createData, createFile)
			if err != nil {
				return err
			}
			return app.CallMCPTool(cmd.Context(), "create_scheme", payload, false, false)
		},
	}
	createCmd.Flags().StringVar(&createData, "data", "", "JSON object payload")
	createCmd.Flags().StringVar(&createFile, "file", "", "Path to JSON object file (use - for stdin)")

	var (
		updateData string
		updateFile string
	)
	updateCmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update an existing color scheme",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := app.ReadJSONObject(updateData, updateFile)
			if err != nil {
				return err
			}
			payload["schemeId"] = args[0]
			return app.CallMCPTool(cmd.Context(), "update_scheme", payload, false, false)
		},
	}
	updateCmd.Flags().StringVar(&updateData, "data", "", "JSON object payload")
	updateCmd.Flags().StringVar(&updateFile, "file", "", "Path to JSON object file (use - for stdin)")

	deleteCmd := &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a color scheme by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callDeleteObject(cmd.Context(), app, "Scheme", args[0])
		},
	}

	schemesCmd.AddCommand(listCmd, getCmd, createCmd, updateCmd, deleteCmd)
	return schemesCmd
}
