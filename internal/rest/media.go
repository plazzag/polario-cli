package rest

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
)

const (
	mediaAdminUploadRoute = "/api/media/admin"
	mediaNullFieldValue   = "null"
)

// MediaUploadOptions configures a media upload to /api/media/admin.
type MediaUploadOptions struct {
	FilePath    string
	FolderID    string
	ProjectID   string
	Title       string
	AltText     string
	Description string
	// Name is a deprecated alias for Title used when Title is empty.
	Name string
}

// UploadMedia uploads a local file and required metadata fields to POST /api/media/admin.
// Polario's admin media upload endpoint requires file, title, altText, description,
// folderId, and projectId; unset folderId/projectId values are sent as the literal string "null".
func (c *Client) UploadMedia(ctx context.Context, opts MediaUploadOptions) (Response, error) {
	if strings.TrimSpace(opts.FilePath) == "" {
		return Response{}, errors.New("rest: media file path is required")
	}

	title := strings.TrimSpace(opts.Title)
	if title == "" {
		title = strings.TrimSpace(opts.Name)
	}
	if title == "" {
		title = filepath.Base(opts.FilePath)
	}

	folderID := strings.TrimSpace(opts.FolderID)
	if folderID == "" {
		folderID = mediaNullFieldValue
	}

	projectID := strings.TrimSpace(opts.ProjectID)
	if projectID == "" {
		projectID = mediaNullFieldValue
	}

	fields := []MultipartField{
		{Name: "file", FilePath: opts.FilePath},
		{Name: "title", Value: title},
		{Name: "altText", Value: opts.AltText},
		{Name: "description", Value: opts.Description},
		{Name: "folderId", Value: folderID},
		{Name: "projectId", Value: projectID},
	}

	return c.DoMultipart(ctx, http.MethodPost, mediaAdminUploadRoute, fields)
}
