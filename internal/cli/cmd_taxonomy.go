package cli

import (
	"errors"
	"strings"

	"github.com/spf13/cobra"
)

func newKeywordsCmd(app *App) *cobra.Command {
	keywordsCmd := &cobra.Command{
		Use:   "keywords",
		Short: "Manage Polario keywords and keyword categories",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List all keywords",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return callListObjects(cmd.Context(), app, "Keyword", "")
		},
	}

	var searchQuery string
	searchCmd := &cobra.Command{
		Use:   "search",
		Short: "Search keywords by query",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(searchQuery) == "" {
				return NewUsageError(errors.New("--query is required"))
			}
			return callSearchObject(cmd.Context(), app, "Keyword", searchQuery, "", 0)
		},
	}
	searchCmd.Flags().StringVar(&searchQuery, "query", "", "Search text query")

	var (
		createData string
		createFile string
	)
	createCmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new keyword",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			payload, err := app.ReadJSONObject(createData, createFile)
			if err != nil {
				return err
			}
			return app.CallMCPTool(cmd.Context(), "create_keyword", payload, false, false)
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
		Short: "Update an existing keyword",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := app.ReadJSONObject(updateData, updateFile)
			if err != nil {
				return err
			}
			payload["id"] = args[0]
			return app.CallMCPTool(cmd.Context(), "update_keyword", payload, false, false)
		},
	}
	updateCmd.Flags().StringVar(&updateData, "data", "", "JSON object payload")
	updateCmd.Flags().StringVar(&updateFile, "file", "", "Path to JSON object file (use - for stdin)")

	deleteCmd := &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a keyword by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callDeleteObject(cmd.Context(), app, "Keyword", args[0])
		},
	}

	categoryCmd := &cobra.Command{
		Use:   "category",
		Short: "Manage keyword categories",
	}

	var (
		catUpdateData string
		catUpdateFile string
	)
	catUpdateCmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update an existing keyword category",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := app.ReadJSONObject(catUpdateData, catUpdateFile)
			if err != nil {
				return err
			}
			payload["id"] = args[0]
			return app.CallMCPTool(cmd.Context(), "update_keyword_category", payload, false, false)
		},
	}
	catUpdateCmd.Flags().StringVar(&catUpdateData, "data", "", "JSON object payload")
	catUpdateCmd.Flags().StringVar(&catUpdateFile, "file", "", "Path to JSON object file (use - for stdin)")
	categoryCmd.AddCommand(catUpdateCmd)

	keywordsCmd.AddCommand(listCmd, searchCmd, createCmd, updateCmd, deleteCmd, categoryCmd)
	return keywordsCmd
}

func newLocationsCmd(app *App) *cobra.Command {
	locationsCmd := &cobra.Command{
		Use:   "locations",
		Short: "Manage Polario locations",
	}

	var listProjectID string
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List locations",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return callListObjects(cmd.Context(), app, "Location", listProjectID)
		},
	}
	listCmd.Flags().StringVar(&listProjectID, "project", "", "Filter locations by project ID")

	getCmd := &cobra.Command{
		Use:   "get <id>",
		Short: "Get a location by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callGetObject(cmd.Context(), app, "Location", args[0])
		},
	}

	var (
		createData string
		createFile string
	)
	createCmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new location",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			payload, err := app.ReadJSONObject(createData, createFile)
			if err != nil {
				return err
			}
			return app.CallMCPTool(cmd.Context(), "create_location", payload, false, false)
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
		Short: "Update an existing location",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := app.ReadJSONObject(updateData, updateFile)
			if err != nil {
				return err
			}
			payload["locationId"] = args[0]
			return app.CallMCPTool(cmd.Context(), "update_location", payload, false, false)
		},
	}
	updateCmd.Flags().StringVar(&updateData, "data", "", "JSON object payload")
	updateCmd.Flags().StringVar(&updateFile, "file", "", "Path to JSON object file (use - for stdin)")

	deleteCmd := &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a location by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callDeleteObject(cmd.Context(), app, "Location", args[0])
		},
	}

	locationsCmd.AddCommand(listCmd, getCmd, createCmd, updateCmd, deleteCmd)
	return locationsCmd
}
