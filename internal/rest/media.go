package rest

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

const mediaAdminUploadRoute = "/api/media/admin"

// MediaUploadOptions configures a media upload to /api/media/admin.
type MediaUploadOptions struct {
	FilePath  string
	FolderID  string
	ProjectID string
	Name      string
}

// UploadMedia uploads a local file and optional metadata fields to POST /api/media/admin.
func (c *Client) UploadMedia(ctx context.Context, opts MediaUploadOptions) (Response, error) {
	if strings.TrimSpace(opts.FilePath) == "" {
		return Response{}, errors.New("rest: media file path is required")
	}

	fields := make([]MultipartField, 0, 4)
	fields = append(fields, MultipartField{
		Name:     "file",
		FilePath: opts.FilePath,
	})
	if opts.FolderID != "" {
		fields = append(fields, MultipartField{
			Name:  "folderId",
			Value: opts.FolderID,
		})
	}
	if opts.ProjectID != "" {
		fields = append(fields, MultipartField{
			Name:  "projectId",
			Value: opts.ProjectID,
		})
	}
	if opts.Name != "" {
		fields = append(fields, MultipartField{
			Name:  "name",
			Value: opts.Name,
		})
	}

	return c.DoMultipart(ctx, http.MethodPost, mediaAdminUploadRoute, fields)
}
