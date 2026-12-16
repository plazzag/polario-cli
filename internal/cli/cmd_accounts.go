package cli

import (
	"errors"
	"strings"

	"github.com/plazzag/polario-cli/internal/bulk"
	"github.com/spf13/cobra"
)

func newAccountsCmd(app *App) *cobra.Command {
	accountsCmd := &cobra.Command{
		Use:   "accounts",
		Short: "Manage Polario accounts",
	}

	accountsCmd.AddCommand(
		newAccountsListCmd(app),
		newAccountsSearchCmd(app),
		newAccountsGetCmd(app),
		newAccountsConfigCmd(app),
		newAccountsCreateCmd(app),
		newAccountsUpdateCmd(app),
		newAccountsDeleteCmd(app),
	)

	return accountsCmd
}

func newAccountsListCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List all accounts",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return callListObjects(cmd.Context(), app, "Account", "")
		},
	}
}

func newAccountsSearchCmd(app *App) *cobra.Command {
	var (
		query string
		limit int
	)

	cmd := &cobra.Command{
		Use:   "search",
		Short: "Search accounts by query",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(query) == "" {
				return NewUsageError(errors.New("--query is required"))
			}
			return callSearchObject(cmd.Context(), app, "Account", query, "", limit)
		},
	}

	cmd.Flags().StringVar(&query, "query", "", "Search text query")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of results")
	return cmd
}

func newAccountsGetCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "get <id>",
		Short: "Get an account by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callGetObject(cmd.Context(), app, "Account", args[0])
		},
	}
}

func newAccountsConfigCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "config",
		Short: "Get account configuration and profile schema",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return app.CallMCPTool(cmd.Context(), "get_account_config", map[string]any{}, false, false)
		},
	}
}

func newAccountsCreateCmd(app *App) *cobra.Command {
	var (
		email     string
		firstName string
		lastName  string
		dataFlag  string
		fileFlag  string
		csvFlag   string
		failFast  bool
	)

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a single account or bulk-create accounts from --file / --csv",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			hasData := strings.TrimSpace(dataFlag) != ""
			hasFile := strings.TrimSpace(fileFlag) != ""
			hasCSV := strings.TrimSpace(csvFlag) != ""

			sources := 0
			if hasData {
				sources++
			}
			if hasFile {
				sources++
			}
			if hasCSV {
				sources++
			}
			if sources > 1 {
				return NewUsageError(errors.New("--data, --file, and --csv are mutually exclusive"))
			}

			applyAccountFlags := func(dst map[string]any) {
				if cmd.Flags().Changed("email") {
					dst["email"] = email
				}
				if cmd.Flags().Changed("firstname") {
					dst["firstName"] = firstName
				}
				if cmd.Flags().Changed("lastname") {
					dst["lastName"] = lastName
				}
			}

			if hasCSV {
				items, err := bulk.ReadItems("", csvFlag, app.stdin())
				if err != nil {
					return NewUsageError(err)
				}
				return runBulkMCPChunks(
					cmd.Context(),
					app,
					items,
					1,
					failFast,
					"create_account",
					"",
					func(chunk []map[string]any) map[string]any {
						return map[string]any{"data": chunk[0]}
					},
				)
			}

			if hasFile {
				items, err := bulk.ReadItems(fileFlag, "", app.stdin())
				if err != nil {
					return NewUsageError(err)
				}
				if len(items) == 1 {
					applyAccountFlags(items[0])
					return app.CallMCPTool(cmd.Context(), "create_account", items[0], false, false)
				}
				return runBulkMCPChunks(
					cmd.Context(),
					app,
					items,
					1,
					failFast,
					"create_account",
					"",
					func(chunk []map[string]any) map[string]any {
						return map[string]any{"data": chunk[0]}
					},
				)
			}

			payload, err := app.ReadJSONObject(dataFlag, "")
			if err != nil {
				return err
			}
			applyAccountFlags(payload)
			return app.CallMCPTool(cmd.Context(), "create_account", payload, false, false)
		},
	}

	cmd.Flags().StringVar(&email, "email", "", "Account email address")
	cmd.Flags().StringVar(&firstName, "firstname", "", "Account first name")
	cmd.Flags().StringVar(&lastName, "lastname", "", "Account last name")
	cmd.Flags().StringVar(&dataFlag, "data", "", "JSON object payload")
	cmd.Flags().StringVar(&fileFlag, "file", "", "Path to JSON/JSONL file (use - for stdin)")
	cmd.Flags().StringVar(&csvFlag, "csv", "", "Path to CSV file for bulk account creation (use - for stdin)")
	cmd.Flags().BoolVar(&failFast, "fail-fast", false, "Stop bulk creation on first failure")
	return cmd
}

func newAccountsUpdateCmd(app *App) *cobra.Command {
	var (
		dataFlag string
		fileFlag string
	)

	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update an existing account",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := app.ReadJSONObject(dataFlag, fileFlag)
			if err != nil {
				return err
			}
			payload["accountId"] = args[0]
			return app.CallMCPTool(cmd.Context(), "update_account", payload, false, false)
		},
	}

	cmd.Flags().StringVar(&dataFlag, "data", "", "JSON object payload")
	cmd.Flags().StringVar(&fileFlag, "file", "", "Path to JSON object file (use - for stdin)")
	return cmd
}

func newAccountsDeleteCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete an account by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callDeleteObject(cmd.Context(), app, "Account", args[0])
		},
	}
}

func newGroupsCmd(app *App) *cobra.Command {
	groupsCmd := &cobra.Command{
		Use:   "groups",
		Short: "Manage Polario groups",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List all groups",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return callListObjects(cmd.Context(), app, "Group", "")
		},
	}

	getCmd := &cobra.Command{
		Use:   "get <id>",
		Short: "Get a group by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callGetObject(cmd.Context(), app, "Group", args[0])
		},
	}

	var (
		groupName  string
		createData string
		createFile string
	)
	createCmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new group",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			payload, err := app.ReadJSONObject(createData, createFile)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("name") {
				payload["title"] = groupName
			}
			return app.CallMCPTool(cmd.Context(), "create_group", payload, false, false)
		},
	}
	createCmd.Flags().StringVar(&groupName, "name", "", "Group display name (title)")
	createCmd.Flags().StringVar(&createData, "data", "", "JSON object payload")
	createCmd.Flags().StringVar(&createFile, "file", "", "Path to JSON object file (use - for stdin)")

	var (
		updateData string
		updateFile string
	)
	updateCmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update an existing group",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := app.ReadJSONObject(updateData, updateFile)
			if err != nil {
				return err
			}
			payload["id"] = args[0]
			return app.CallMCPTool(cmd.Context(), "update_group", payload, false, false)
		},
	}
	updateCmd.Flags().StringVar(&updateData, "data", "", "JSON object payload")
	updateCmd.Flags().StringVar(&updateFile, "file", "", "Path to JSON object file (use - for stdin)")

	deleteCmd := &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a group by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callDeleteObject(cmd.Context(), app, "Group", args[0])
		},
	}

	groupsCmd.AddCommand(listCmd, getCmd, createCmd, updateCmd, deleteCmd)
	return groupsCmd
}
