package cli

import (
	"errors"
	"strings"

	"github.com/plazzag/polario-cli/internal/bulk"
	"github.com/spf13/cobra"
)

func newCalendarsCmd(app *App) *cobra.Command {
	calendarsCmd := &cobra.Command{
		Use:   "calendars",
		Short: "Manage Polario calendars, agenda entries, and bookings",
	}

	calendarsCmd.AddCommand(
		newCalendarsListCmd(app),
		newCalendarsGetCmd(app),
		newCalendarsConfigCmd(app),
		newCalendarsCreateCmd(app),
		newCalendarsUpdateCmd(app),
		newCalendarsDeleteCmd(app),
		newCalendarsEntriesCmd(app),
		newCalendarsBookCmd(app),
	)

	return calendarsCmd
}

func newCalendarsListCmd(app *App) *cobra.Command {
	var projectID string

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List calendars",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return callListObjects(cmd.Context(), app, "Calendar", projectID)
		},
	}

	cmd.Flags().StringVar(&projectID, "project", "", "Filter calendars by project ID")
	return cmd
}

func newCalendarsGetCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "get <id>",
		Short: "Get a calendar by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callGetObject(cmd.Context(), app, "Calendar", args[0])
		},
	}
}

func newCalendarsConfigCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "config <id>",
		Short: "Get calendar configuration and custom field definitions",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return app.CallMCPTool(cmd.Context(), "get_calendar_config", map[string]any{
				"calendarId": args[0],
			}, false, false)
		},
	}
}

func newCalendarsCreateCmd(app *App) *cobra.Command {
	var (
		projectID string
		title     string
		dataFlag  string
		fileFlag  string
	)

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new calendar",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			payload, err := app.ReadJSONObject(dataFlag, fileFlag)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("project") {
				payload["projectId"] = projectID
			}
			if cmd.Flags().Changed("title") {
				payload["title"] = title
			}
			return app.CallMCPTool(cmd.Context(), "create_calendar", payload, false, false)
		},
	}

	cmd.Flags().StringVar(&projectID, "project", "", "Project ID")
	cmd.Flags().StringVar(&title, "title", "", "Calendar title")
	cmd.Flags().StringVar(&dataFlag, "data", "", "JSON object payload")
	cmd.Flags().StringVar(&fileFlag, "file", "", "Path to JSON object file (use - for stdin)")
	return cmd
}

func newCalendarsUpdateCmd(app *App) *cobra.Command {
	var (
		dataFlag string
		fileFlag string
	)

	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update an existing calendar",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := app.ReadJSONObject(dataFlag, fileFlag)
			if err != nil {
				return err
			}
			payload["calendarId"] = args[0]
			return app.CallMCPTool(cmd.Context(), "update_calendar", payload, false, false)
		},
	}

	cmd.Flags().StringVar(&dataFlag, "data", "", "JSON object payload")
	cmd.Flags().StringVar(&fileFlag, "file", "", "Path to JSON object file (use - for stdin)")
	return cmd
}

func newCalendarsDeleteCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a calendar by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callDeleteObject(cmd.Context(), app, "Calendar", args[0])
		},
	}
}

func newCalendarsEntriesCmd(app *App) *cobra.Command {
	entriesCmd := &cobra.Command{
		Use:   "entries",
		Short: "List, bulk-create, and bulk-update calendar entries",
	}

	var listProjectID string
	listCmd := &cobra.Command{
		Use:   "list <calendar-id>",
		Short: "List entries for a calendar",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(listProjectID) == "" {
				return NewUsageError(errors.New("--project is required"))
			}
			payload := map[string]any{
				"calendarId": args[0],
				"projectId":  strings.TrimSpace(listProjectID),
			}
			return app.CallMCPTool(cmd.Context(), "get_calendar_entries", payload, false, false)
		},
	}
	listCmd.Flags().StringVar(&listProjectID, "project", "", "Project ID containing the calendar (required)")

	var (
		createFile     string
		createCSV      string
		createFailFast bool
	)
	createCmd := &cobra.Command{
		Use:   "create <calendar-id>",
		Short: "Bulk-create calendar entries in 100-item chunks from JSON/JSONL/CSV",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			items, err := bulk.ReadItems(createFile, createCSV, app.stdin())
			if err != nil {
				return NewUsageError(err)
			}
			injectFieldIfMissing(items, "calendarId", args[0])
			return runBulkMCPChunks(
				cmd.Context(),
				app,
				items,
				bulk.DefaultChunkSize,
				createFailFast,
				"create_calendar_entries",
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
		Use:   "update <calendar-id>",
		Short: "Bulk-update calendar entries in 100-item chunks from JSON/JSONL/CSV",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			items, err := bulk.ReadItems(updateFile, updateCSV, app.stdin())
			if err != nil {
				return NewUsageError(err)
			}
			injectFieldIfMissing(items, "calendarId", args[0])
			return runBulkMCPChunks(
				cmd.Context(),
				app,
				items,
				bulk.DefaultChunkSize,
				updateFailFast,
				"update_calendar_entries",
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

func newCalendarsBookCmd(app *App) *cobra.Command {
	var (
		dataFlag string
		fileFlag string
	)

	cmd := &cobra.Command{
		Use:   "book",
		Short: "Create a calendar booking",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			payload, err := app.ReadJSONObject(dataFlag, fileFlag)
			if err != nil {
				return err
			}
			return app.CallMCPTool(cmd.Context(), "create_calendar_booking", payload, false, false)
		},
	}

	cmd.Flags().StringVar(&dataFlag, "data", "", "JSON object payload")
	cmd.Flags().StringVar(&fileFlag, "file", "", "Path to JSON object file (use - for stdin)")
	return cmd
}
