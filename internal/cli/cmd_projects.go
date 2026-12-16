package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/spf13/cobra"
)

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
		title       string
		timezone    string
		description string
		published   bool
		dataFlag    string
		fileFlag    string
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
			if cmd.Flags().Changed("description") {
				payload["description"] = description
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
	cmd.Flags().StringVar(&description, "description", "", "Project description")
	cmd.Flags().BoolVar(&published, "published", false, "Set project status to Published")
	cmd.Flags().StringVar(&dataFlag, "data", "", "JSON object payload")
	cmd.Flags().StringVar(&fileFlag, "file", "", "Path to JSON object file (use - for stdin)")
	return cmd
}

func newProjectsUpdateCmd(app *App) *cobra.Command {
	var (
		title       string
		timezone    string
		description string
		image       string
		published   bool
		dataFlag    string
		fileFlag    string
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
			if cmd.Flags().Changed("description") {
				payload["description"] = description
			}
			if cmd.Flags().Changed("image") {
				trimmedImage := strings.TrimSpace(image)
				if trimmedImage == "" || strings.EqualFold(trimmedImage, "null") {
					payload["image"] = nil
				} else {
					payload["image"] = trimmedImage
				}
			}
			if cmd.Flags().Changed("published") {
				if published {
					payload["status"] = "Published"
				} else {
					payload["status"] = "Draft"
				}
			}

			if _, hasImage := payload["image"]; !hasImage {
				preserved, err := fetchProjectImage(cmd.Context(), app, args[0])
				if err != nil {
					return err
				}
				payload["image"] = preserved
			}

			return app.CallMCPTool(cmd.Context(), "update_project", payload, false, false)
		},
	}

	cmd.Flags().StringVar(&title, "title", "", "Project title")
	cmd.Flags().StringVar(&timezone, "timezone", "", "IANA time zone (e.g. Europe/Berlin)")
	cmd.Flags().StringVar(&description, "description", "", "Project description")
	cmd.Flags().StringVar(&image, "image", "", "Project media image ID (or \"null\" to clear; preserved automatically if omitted)")
	cmd.Flags().BoolVar(&published, "published", false, "Set project status to Published")
	cmd.Flags().StringVar(&dataFlag, "data", "", "JSON object payload")
	cmd.Flags().StringVar(&fileFlag, "file", "", "Path to JSON object file (use - for stdin)")
	return cmd
}

func fetchProjectImage(ctx context.Context, app *App, projectID string) (any, error) {
	callCtx, cancel := app.withTimeout(ctx)
	defer cancel()

	client, _, err := app.ConnectMCP(callCtx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()

	res, err := client.CallTool(callCtx, "get_object", map[string]any{
		"data": map[string]any{
			"objectType": "Project",
			"objectId":   projectID,
		},
	})
	if err != nil {
		return nil, err
	}
	if res != nil && res.IsError {
		return nil, NewDomainError(toolResultError(res))
	}

	parsed, ok := parseToolResultJSON(res)
	if !ok {
		return nil, nil
	}
	obj, ok := parsed.(map[string]any)
	if !ok {
		return nil, nil
	}
	return obj["image"], nil
}

func newProjectsDeleteCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a Polario project by ID (via REST DELETE /api/project/admin/{id})",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			projectID := strings.TrimSpace(args[0])
			if projectID == "" {
				return NewUsageError(errors.New("project ID must not be empty"))
			}
			route := fmt.Sprintf("/api/project/admin/%s", url.PathEscape(projectID))
			return callPolarioAPI(cmd.Context(), app, "DELETE", route, nil)
		},
	}
}
