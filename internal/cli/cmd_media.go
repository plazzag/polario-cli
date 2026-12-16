package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/rest"
	"github.com/spf13/cobra"
)

type mediaUploadResult struct {
	File       string `json:"file"`
	StatusCode int    `json:"statusCode"`
	ID         string `json:"id,omitempty"`
	MimeType   string `json:"mimeType,omitempty"`
	URL        string `json:"url,omitempty"`
	Response   any    `json:"response,omitempty"`
	Error      string `json:"error,omitempty"`
}

func newMediaCmd(app *App) *cobra.Command {
	mediaCmd := &cobra.Command{
		Use:   "media",
		Short: "Upload and manage Polario media assets",
	}

	mediaCmd.AddCommand(
		newMediaUploadCmd(app),
		newMediaListCmd(app),
		newMediaGetCmd(app),
		newMediaDeleteCmd(app),
	)

	return mediaCmd
}

func newMediaUploadCmd(app *App) *cobra.Command {
	var (
		folderID    string
		projectID   string
		title       string
		name        string
		altText     string
		description string
	)

	cmd := &cobra.Command{
		Use:   "upload <file>...",
		Short: "Upload one or more local files to the Polario media library",
		Args:  wrapArgs(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("title") && cmd.Flags().Changed("name") {
				return NewUsageError(errors.New("--title and --name cannot be used together"))
			}
			effectiveTitle := title
			if !cmd.Flags().Changed("title") && cmd.Flags().Changed("name") {
				effectiveTitle = name
			}

			restClient, _, err := app.NewRESTClient(cmd.Context())
			if err != nil {
				return err
			}

			results := make([]mediaUploadResult, 0, len(args))
			failedCount := 0

			for _, filePath := range args {
				callCtx, cancel := app.withTimeout(cmd.Context())
				resp, err := restClient.UploadMedia(callCtx, rest.MediaUploadOptions{
					FilePath:    filePath,
					FolderID:    folderID,
					ProjectID:   projectID,
					Title:       effectiveTitle,
					AltText:     altText,
					Description: description,
				})
				cancel()

				if err != nil {
					if len(args) == 1 || errors.Is(err, auth.ErrAuthExpired) {
						return err
					}
					failedCount++
					results = append(results, mediaUploadResult{
						File:  filePath,
						Error: err.Error(),
					})
					continue
				}

				item := decodeMediaUploadResponse(filePath, resp)
				if resp.StatusCode >= 400 {
					failedCount++
					if item.Error == "" {
						item.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
					}
				}
				results = append(results, item)
			}

			if app.JSONOutput {
				if len(results) == 1 {
					if err := WriteJSON(app.stdout(), results[0]); err != nil {
						return err
					}
				} else {
					if err := WriteJSON(app.stdout(), results); err != nil {
						return err
					}
				}
			} else {
				rows := make([][]string, 0, len(results))
				for _, r := range results {
					status := strconv.Itoa(r.StatusCode)
					if r.StatusCode == 0 {
						status = "ERR"
					}
					urlOrErr := r.URL
					if r.Error != "" {
						urlOrErr = r.Error
					}
					rows = append(rows, []string{r.File, status, r.ID, r.MimeType, urlOrErr})
				}
				if err := WriteTable(app.stdout(), []string{"FILE", "STATUS", "ID", "MIME_TYPE", "URL"}, rows); err != nil {
					return err
				}
			}

			if failedCount > 0 {
				return NewDomainError(fmt.Errorf("%d of %d media upload(s) failed", failedCount, len(args)))
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&folderID, "folder", "", "Target media folder ID (defaults to \"null\" when omitted)")
	cmd.Flags().StringVar(&projectID, "project", "", "Target project ID (defaults to \"null\" when omitted)")
	cmd.Flags().StringVar(&title, "title", "", "Display title for the uploaded media (defaults to file basename)")
	cmd.Flags().StringVar(&name, "name", "", "Alias for --title")
	cmd.Flags().StringVar(&altText, "alt-text", "", "Alternative text for the uploaded media")
	cmd.Flags().StringVar(&description, "description", "", "Description for the uploaded media")
	return cmd
}

func decodeMediaUploadResponse(filePath string, resp rest.Response) mediaUploadResult {
	result := mediaUploadResult{
		File:       filePath,
		StatusCode: resp.StatusCode,
	}

	trimmed := bytes.TrimSpace(resp.Body)
	if len(trimmed) == 0 {
		return result
	}

	if json.Valid(trimmed) {
		var parsed any
		if err := json.Unmarshal(trimmed, &parsed); err == nil {
			result.Response = parsed
			if obj, ok := parsed.(map[string]any); ok {
				result.ID = firstStringField(obj, "id", "_id", "mediaId")
				result.MimeType = firstStringField(obj, "mimeType", "mimetype", "contentType")
				result.URL = firstStringField(obj, "url", "fileUrl", "path")
				if resp.StatusCode >= 400 {
					result.Error = firstStringField(obj, "error", "message")
				}
			}
			return result
		}
	}

	text := strings.TrimSpace(string(trimmed))
	if resp.StatusCode >= 400 {
		result.Error = text
	} else {
		result.Response = text
	}
	return result
}

func firstStringField(obj map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func newMediaListCmd(app *App) *cobra.Command {
	var projectID string

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List media assets",
		Args:  wrapArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return callListObjects(cmd.Context(), app, "Media", projectID)
		},
	}

	cmd.Flags().StringVar(&projectID, "project", "", "Filter media assets by project ID")
	return cmd
}

func newMediaGetCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "get <id>",
		Short: "Get a media asset by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callGetObject(cmd.Context(), app, "Media", args[0])
		},
	}
}

func newMediaDeleteCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a media asset by ID",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callDeleteObject(cmd.Context(), app, "Media", args[0])
		},
	}
}
