package cli

import (
	"github.com/plazzag/polario-cli/internal/bulk"
	"github.com/spf13/cobra"
)

func newDirectoriesCmd(app *App) *cobra.Command {
	directoriesCmd := &cobra.Command{
		Use:   "directories",
		Short: "Manage Polario directories and directory entries",
	}

	directoriesCmd.AddCommand(
		newDirectoriesListCmd(app),
		newDirectoriesGetCmd(app),
		newDirectoriesConfigCmd(app),
		newDirectoriesCreateCmd(app),
		newDirectoriesUpdateCmd(app),
		newDirectoriesDeleteCmd(app),
		newDirectoriesEntriesCmd(app),
	)

	return directoriesCmd
}

func newDirectoriesListCmd(app *App) *cobra.Command {
	var projectID string

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List directories",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return callListObjects(cmd.Context(), app, "Directory", projectID)
		},
	}

	cmd.Flags().StringVar(&projectID, "project", "", "Filter directories by project ID")
	return cmd
}

func newDirectoriesGetCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "get <id>",
		Short: "Get a directory by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callGetObject(cmd.Context(), app, "Directory", args[0])
		},
	}
}

func newDirectoriesConfigCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "config <id>",
		Short: "Get directory configuration and custom field definitions",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return app.CallMCPTool(cmd.Context(), "get_directory_config", map[string]any{
				"directoryId": args[0],
			}, false, false)
		},
	}
}

func newDirectoriesCreateCmd(app *App) *cobra.Command {
	var (
		dataFlag string
		fileFlag string
	)

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new directory",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			payload, err := app.ReadJSONObject(dataFlag, fileFlag)
			if err != nil {
				return err
			}
			return app.CallMCPTool(cmd.Context(), "create_directory", payload, false, false)
		},
	}

	cmd.Flags().StringVar(&dataFlag, "data", "", "JSON object payload")
	cmd.Flags().StringVar(&fileFlag, "file", "", "Path to JSON object file (use - for stdin)")
	return cmd
}

func newDirectoriesUpdateCmd(app *App) *cobra.Command {
	var (
		dataFlag string
		fileFlag string
	)

	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update an existing directory",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := app.ReadJSONObject(dataFlag, fileFlag)
			if err != nil {
				return err
			}
			payload["directoryId"] = args[0]
			return app.CallMCPTool(cmd.Context(), "update_directory", payload, false, false)
		},
	}

	cmd.Flags().StringVar(&dataFlag, "data", "", "JSON object payload")
	cmd.Flags().StringVar(&fileFlag, "file", "", "Path to JSON object file (use - for stdin)")
	return cmd
}

func newDirectoriesDeleteCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a directory by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callDeleteObject(cmd.Context(), app, "Directory", args[0])
		},
	}
}

func newDirectoriesEntriesCmd(app *App) *cobra.Command {
	entriesCmd := &cobra.Command{
		Use:   "entries",
		Short: "List, bulk-create, and bulk-update directory entries",
	}

	listCmd := &cobra.Command{
		Use:   "list <directory-id>",
		Short: "List entries (rows) for a directory",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return app.CallMCPTool(cmd.Context(), "get_directory_entries", map[string]any{
				"directoryId": args[0],
			}, false, false)
		},
	}

	var (
		createFile     string
		createCSV      string
		createFailFast bool
	)
	createCmd := &cobra.Command{
		Use:   "create <directory-id>",
		Short: "Bulk-create directory entries in 100-item chunks from JSON/JSONL/CSV",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			items, err := bulk.ReadItems(createFile, createCSV, app.stdin())
			if err != nil {
				return NewUsageError(err)
			}
			injectFieldIfMissing(items, "directoryId", args[0])
			return runBulkMCPChunks(
				cmd.Context(),
				app,
				items,
				bulk.DefaultChunkSize,
				createFailFast,
				"create_directory_entries",
				"created",
				func(chunk []map[string]any) map[string]any {
					return map[string]any{"data": chunk}
				},
			)
		},
	}
	createCmd.Flags().StringVar(&createFile, "file", "", "Path to JSON/JSONL file (use - for stdin)")
	createCmd.Flags().StringVar(&createCSV, "csv", "", "Path to CSV file (use - for stdin)")
	createCmd.Flags().BoolVar(&createFailFast, "fail-fast", false, "Stop on first failed chunk")

	var (
		updateFile     string
		updateCSV      string
		updateFailFast bool
	)
	updateCmd := &cobra.Command{
		Use:   "update <directory-id>",
		Short: "Bulk-update directory entries in 100-item chunks from JSON/JSONL/CSV",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			items, err := bulk.ReadItems(updateFile, updateCSV, app.stdin())
			if err != nil {
				return NewUsageError(err)
			}
			injectFieldIfMissing(items, "directoryId", args[0])
			return runBulkMCPChunks(
				cmd.Context(),
				app,
				items,
				bulk.DefaultChunkSize,
				updateFailFast,
				"update_directory_entries",
				"updated",
				func(chunk []map[string]any) map[string]any {
					return map[string]any{"data": chunk}
				},
			)
		},
	}
	updateCmd.Flags().StringVar(&updateFile, "file", "", "Path to JSON/JSONL file (use - for stdin)")
	updateCmd.Flags().StringVar(&updateCSV, "csv", "", "Path to CSV file (use - for stdin)")
	updateCmd.Flags().BoolVar(&updateFailFast, "fail-fast", false, "Stop on first failed chunk")

	entriesCmd.AddCommand(listCmd, createCmd, updateCmd)
	return entriesCmd
}
