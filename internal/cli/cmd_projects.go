package cli

import "github.com/spf13/cobra"

func newProjectsCmd(app *App) *cobra.Command {
	projectsCmd := &cobra.Command{
		Use:   "projects",
		Short: "Manage Polario projects",
	}

	projectsCmd.AddCommand(
		newProjectsListCmd(app),
		newProjectsGetCmd(app),
		newProjectsCreateCmd(app),
		newProjectsUpdateCmd(app),
		newProjectsDeleteCmd(app),
	)

	return projectsCmd
}

func newProjectsListCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List all Polario projects",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return callListObjects(cmd.Context(), app, "Project", "")
		},
	}
}

func newProjectsGetCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "get <id>",
		Short: "Get a Polario project by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callGetObject(cmd.Context(), app, "Project", args[0])
		},
	}
}

func newProjectsCreateCmd(app *App) *cobra.Command {
	var (
		title     string
		timezone  string
		start     string
		end       string
		published bool
		dataFlag  string
		fileFlag  string
	)

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new Polario project",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			payload, err := app.ReadJSONObject(dataFlag, fileFlag)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("title") {
				payload["title"] = title
			}
			if cmd.Flags().Changed("timezone") {
				payload["timeZone"] = timezone
			}
			if cmd.Flags().Changed("start") {
				payload["start"] = start
			}
			if cmd.Flags().Changed("end") {
				payload["end"] = end
			}
			if cmd.Flags().Changed("published") {
				if published {
					payload["status"] = "Published"
				} else {
					payload["status"] = "Draft"
				}
			}

			return app.CallMCPTool(cmd.Context(), "create_project", payload, false, false)
		},
	}

	cmd.Flags().StringVar(&title, "title", "", "Project title")
	cmd.Flags().StringVar(&timezone, "timezone", "", "IANA time zone (e.g. Europe/Berlin)")
	cmd.Flags().StringVar(&start, "start", "", "Start timestamp (RFC3339)")
	cmd.Flags().StringVar(&end, "end", "", "End timestamp (RFC3339)")
	cmd.Flags().BoolVar(&published, "published", false, "Set project status to Published")
	cmd.Flags().StringVar(&dataFlag, "data", "", "JSON object payload")
	cmd.Flags().StringVar(&fileFlag, "file", "", "Path to JSON object file (use - for stdin)")
	return cmd
}

func newProjectsUpdateCmd(app *App) *cobra.Command {
	var (
		title     string
		timezone  string
		published bool
		dataFlag  string
		fileFlag  string
	)

	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update an existing Polario project",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := app.ReadJSONObject(dataFlag, fileFlag)
			if err != nil {
				return err
			}
			payload["projectId"] = args[0]
			if cmd.Flags().Changed("title") {
				payload["title"] = title
			}
			if cmd.Flags().Changed("timezone") {
				payload["timeZone"] = timezone
			}
			if cmd.Flags().Changed("published") {
				if published {
					payload["status"] = "Published"
				} else {
					payload["status"] = "Draft"
				}
			}

			return app.CallMCPTool(cmd.Context(), "update_project", payload, false, false)
		},
	}

	cmd.Flags().StringVar(&title, "title", "", "Project title")
	cmd.Flags().StringVar(&timezone, "timezone", "", "IANA time zone (e.g. Europe/Berlin)")
	cmd.Flags().BoolVar(&published, "published", false, "Set project status to Published")
	cmd.Flags().StringVar(&dataFlag, "data", "", "JSON object payload")
	cmd.Flags().StringVar(&fileFlag, "file", "", "Path to JSON object file (use - for stdin)")
	return cmd
}

func newProjectsDeleteCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a Polario project by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callDeleteObject(cmd.Context(), app, "Project", args[0])
		},
	}
}
