package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
	"github.com/plazzag/polario-cli/internal/mcpclient"
)

func newTestTokenManager(t *testing.T, serverURL string, httpClient *http.Client, accessToken, refreshToken string) (*mcpclient.TokenManager, *config.Store) {
	t.Helper()

	profile := config.Profile{
		Name:          "test",
		InstanceURL:   serverURL + "/", // trailing slash verifies TrimRight in NewClient
		Resource:      serverURL + "/api/mcp",
		TokenEndpoint: serverURL + "/auth/connect/token",
		ClientID:      "cli-test",
		AccessToken:   accessToken,
		RefreshToken:  refreshToken,
		ExpiresAt:     time.Now().Add(1 * time.Hour).Unix(),
		Scope:         auth.ScopeMCPTools,
	}

	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))
	if err := store.UpsertProfile(profile, true); err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}

	return mcpclient.NewTokenManager(store, profile, httpClient), store
}

func writeTempFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
	return path
}

func TestClient_UploadMedia(t *testing.T) {
	binaryPayload := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x01, 0xff}
	filePath := writeTempFile(t, "banner.png", binaryPayload)

	var (
		gotMethod      string
		gotPath        string
		gotSession     string
		gotAuthHeader  string
		gotContentType string
		gotFilename    string
		gotFileBytes   []byte
		gotFolderID    string
		gotProjectID   string
		gotTitle       string
		gotAltText     string
		gotDescription string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotSession = r.Header.Get("Session")
		gotAuthHeader = r.Header.Get("Authorization")
		gotContentType = r.Header.Get("Content-Type")

		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("ParseMultipartForm: %v", err)
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}

		file, hdr, err := r.FormFile("file")
		if err != nil {
			t.Errorf("FormFile(file): %v", err)
			http.Error(w, "missing file", http.StatusBadRequest)
			return
		}
		defer func() { _ = file.Close() }()

		gotFilename = hdr.Filename
		gotFileBytes, err = io.ReadAll(file)
		if err != nil {
			t.Errorf("ReadAll(file): %v", err)
			http.Error(w, "read file failed", http.StatusInternalServerError)
			return
		}

		gotFolderID = r.FormValue("folderId")
		gotProjectID = r.FormValue("projectId")
		gotTitle = r.FormValue("title")
		gotAltText = r.FormValue("altText")
		gotDescription = r.FormValue("description")

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Polario-Upload", "ok")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"media-42"}`))
	}))
	defer srv.Close()

	tm, _ := newTestTokenManager(t, srv.URL, srv.Client(), "session-tok-1", "rt-1")
	client := NewClient(tm, srv.Client())

	resp, err := client.UploadMedia(context.Background(), MediaUploadOptions{
		FilePath:    filePath,
		FolderID:    "folder-7",
		ProjectID:   "proj-9",
		Title:       "Event Banner",
		AltText:     "Summit header banner",
		Description: "Hero image for summit",
	})
	if err != nil {
		t.Fatalf("UploadMedia: %v", err)
	}

	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want %q", gotMethod, http.MethodPost)
	}
	if gotPath != "/api/media/admin" {
		t.Errorf("path = %q, want %q", gotPath, "/api/media/admin")
	}
	if gotSession != "session-tok-1" {
		t.Errorf("Session header = %q, want %q", gotSession, "session-tok-1")
	}
	if gotAuthHeader != "" {
		t.Errorf("Authorization header = %q, want empty", gotAuthHeader)
	}
	if !strings.HasPrefix(gotContentType, "multipart/form-data; boundary=") {
		t.Errorf("Content-Type = %q, want multipart/form-data with boundary", gotContentType)
	}
	if gotFilename != "banner.png" {
		t.Errorf("uploaded filename = %q, want %q", gotFilename, "banner.png")
	}
	if !bytes.Equal(gotFileBytes, binaryPayload) {
		t.Errorf("uploaded file bytes = %x, want %x", gotFileBytes, binaryPayload)
	}
	if gotFolderID != "folder-7" {
		t.Errorf("folderId = %q, want %q", gotFolderID, "folder-7")
	}
	if gotProjectID != "proj-9" {
		t.Errorf("projectId = %q, want %q", gotProjectID, "proj-9")
	}
	if gotTitle != "Event Banner" {
		t.Errorf("title = %q, want %q", gotTitle, "Event Banner")
	}
	if gotAltText != "Summit header banner" {
		t.Errorf("altText = %q, want %q", gotAltText, "Summit header banner")
	}
	if gotDescription != "Hero image for summit" {
		t.Errorf("description = %q, want %q", gotDescription, "Hero image for summit")
	}

	if resp.StatusCode != http.StatusCreated {
		t.Errorf("resp.StatusCode = %d, want %d", resp.StatusCode, http.StatusCreated)
	}
	if got := resp.Headers.Get("X-Polario-Upload"); got != "ok" {
		t.Errorf("resp.Headers.Get(X-Polario-Upload) = %q, want %q", got, "ok")
	}
	if string(resp.Body) != `{"id":"media-42"}` {
		t.Errorf("resp.Body = %q, want %q", string(resp.Body), `{"id":"media-42"}`)
	}
}

func TestClient_UploadMedia_ValidationAndDefaultFields(t *testing.T) {
	var gotFields map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("ParseMultipartForm: %v", err)
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}
		gotFields = r.MultipartForm.Value
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tm, _ := newTestTokenManager(t, srv.URL, srv.Client(), "tok", "rt")
	client := NewClient(tm, srv.Client())

	if _, err := client.UploadMedia(context.Background(), MediaUploadOptions{}); err == nil {
		t.Fatal("UploadMedia with empty FilePath: expected error, got nil")
	}

	filePath := writeTempFile(t, "minimal.txt", []byte("hello"))
	resp, err := client.UploadMedia(context.Background(), MediaUploadOptions{
		FilePath: filePath,
	})
	if err != nil {
		t.Fatalf("UploadMedia minimal: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("resp.StatusCode = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	wantDefaults := map[string]string{
		"title":       "minimal.txt",
		"altText":     "",
		"description": "",
		"folderId":    "null",
		"projectId":   "null",
	}
	for k, want := range wantDefaults {
		vals, ok := gotFields[k]
		if !ok || len(vals) != 1 || vals[0] != want {
			t.Errorf("field %q = %v (present=%v), want [%q]", k, vals, ok, want)
		}
	}

	// Deprecated Name field still acts as Title fallback when Title is empty.
	_, err = client.UploadMedia(context.Background(), MediaUploadOptions{
		FilePath: filePath,
		Name:     "Legacy Title",
	})
	if err != nil {
		t.Fatalf("UploadMedia legacy Name: %v", err)
	}
	if vals := gotFields["title"]; len(vals) != 1 || vals[0] != "Legacy Title" {
		t.Errorf("legacy Name fallback title = %v, want [\"Legacy Title\"]", vals)
	}
}

func TestClient_UploadMedia_401RefreshAndRetry(t *testing.T) {
	payload := []byte("retryable-binary-media-payload")
	filePath := writeTempFile(t, "slide.pdf", payload)

	var (
		uploadAttempts  atomic.Int32
		refreshAttempts atomic.Int32
		retryFileBytes  []byte
		retryFolderID   string
		retrySession    string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/connect/token":
			refreshAttempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "session-tok-refreshed",
				"refresh_token": "rt-rotated",
				"expires_in":    900,
				"scope":         auth.ScopeMCPTools,
				"token_type":    "Bearer",
			})
			return

		case "/api/media/admin":
			attempt := uploadAttempts.Add(1)
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("attempt %d ParseMultipartForm: %v", attempt, err)
				http.Error(w, "bad multipart", http.StatusBadRequest)
				return
			}

			if attempt == 1 {
				if got := r.Header.Get("Session"); got != "session-tok-stale" {
					t.Errorf("attempt 1 Session = %q, want %q", got, "session-tok-stale")
				}
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"expired"}`))
				return
			}

			retrySession = r.Header.Get("Session")
			retryFolderID = r.FormValue("folderId")
			file, _, err := r.FormFile("file")
			if err != nil {
				t.Errorf("attempt 2 FormFile(file): %v", err)
				http.Error(w, "missing file", http.StatusBadRequest)
				return
			}
			defer func() { _ = file.Close() }()
			retryFileBytes, err = io.ReadAll(file)
			if err != nil {
				t.Errorf("attempt 2 ReadAll(file): %v", err)
				http.Error(w, "read failed", http.StatusInternalServerError)
				return
			}

			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"media-retried"}`))
			return

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tm, store := newTestTokenManager(t, srv.URL, srv.Client(), "session-tok-stale", "rt-initial")
	client := NewClient(tm, srv.Client())

	resp, err := client.UploadMedia(context.Background(), MediaUploadOptions{
		FilePath: filePath,
		FolderID: "folder-retry",
	})
	if err != nil {
		t.Fatalf("UploadMedia with 401 retry: %v", err)
	}

	if got := uploadAttempts.Load(); got != 2 {
		t.Errorf("uploadAttempts = %d, want 2", got)
	}
	if got := refreshAttempts.Load(); got != 1 {
		t.Errorf("refreshAttempts = %d, want 1", got)
	}
	if retrySession != "session-tok-refreshed" {
		t.Errorf("retry Session header = %q, want %q", retrySession, "session-tok-refreshed")
	}
	if retryFolderID != "folder-retry" {
		t.Errorf("retry folderId = %q, want %q", retryFolderID, "folder-retry")
	}
	if !bytes.Equal(retryFileBytes, payload) {
		t.Errorf("retry file bytes = %q, want %q", string(retryFileBytes), string(payload))
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("resp.StatusCode = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if string(resp.Body) != `{"id":"media-retried"}` {
		t.Errorf("resp.Body = %q, want %q", string(resp.Body), `{"id":"media-retried"}`)
	}

	persisted, err := store.ResolveProfile("test")
	if err != nil {
		t.Fatalf("ResolveProfile: %v", err)
	}
	if persisted.AccessToken != "session-tok-refreshed" {
		t.Errorf("persisted AccessToken = %q, want %q", persisted.AccessToken, "session-tok-refreshed")
	}
}

func TestClient_DoMultipart(t *testing.T) {
	csvBytes := []byte("id,name\n1,Alice\n2,Bob\n")
	filePath := writeTempFile(t, "attendees.csv", csvBytes)

	var (
		gotMethod   string
		gotPath     string
		gotSession  string
		gotMode     string
		gotFilename string
		gotFileData []byte
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotSession = r.Header.Get("Session")

		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("ParseMultipartForm: %v", err)
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}

		gotMode = r.FormValue("mode")
		file, hdr, err := r.FormFile("import")
		if err != nil {
			t.Errorf("FormFile(import): %v", err)
			http.Error(w, "missing file", http.StatusBadRequest)
			return
		}
		defer func() { _ = file.Close() }()
		gotFilename = hdr.Filename
		gotFileData, err = io.ReadAll(file)
		if err != nil {
			t.Errorf("ReadAll: %v", err)
			http.Error(w, "read failed", http.StatusInternalServerError)
			return
		}

		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"queued":true}`))
	}))
	defer srv.Close()

	tm, _ := newTestTokenManager(t, srv.URL, srv.Client(), "tok-generic", "rt-generic")
	client := NewClient(tm, srv.Client())

	// Route must start with '/'.
	if _, err := client.DoMultipart(context.Background(), http.MethodPost, "api/import", nil); err == nil {
		t.Fatal("DoMultipart without leading slash: expected error, got nil")
	}

	resp, err := client.DoMultipart(context.Background(), http.MethodPut, "/api/custom/import", []MultipartField{
		{Name: "mode", Value: "upsert"},
		{Name: "import", FilePath: filePath},
	})
	if err != nil {
		t.Fatalf("DoMultipart: %v", err)
	}

	if gotMethod != http.MethodPut {
		t.Errorf("method = %q, want %q", gotMethod, http.MethodPut)
	}
	if gotPath != "/api/custom/import" {
		t.Errorf("path = %q, want %q", gotPath, "/api/custom/import")
	}
	if gotSession != "tok-generic" {
		t.Errorf("Session = %q, want %q", gotSession, "tok-generic")
	}
	if gotMode != "upsert" {
		t.Errorf("mode = %q, want %q", gotMode, "upsert")
	}
	if gotFilename != "attendees.csv" {
		t.Errorf("filename = %q, want %q", gotFilename, "attendees.csv")
	}
	if !bytes.Equal(gotFileData, csvBytes) {
		t.Errorf("file data = %q, want %q", string(gotFileData), string(csvBytes))
	}
	if resp.StatusCode != http.StatusAccepted {
		t.Errorf("resp.StatusCode = %d, want %d", resp.StatusCode, http.StatusAccepted)
	}
	if string(resp.Body) != `{"queued":true}` {
		t.Errorf("resp.Body = %q, want %q", string(resp.Body), `{"queued":true}`)
	}
}

func TestClient_DoMultipart_401StillUnauthorized(t *testing.T) {
	filePath := writeTempFile(t, "doc.txt", []byte("secret"))

	var (
		requestAttempts atomic.Int32
		refreshAttempts atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/connect/token":
			refreshAttempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "tok-still-rejected",
				"refresh_token": "rt-2",
				"expires_in":    900,
				"scope":         auth.ScopeMCPTools,
				"token_type":    "Bearer",
			})
			return

		case "/api/custom/upload":
			requestAttempts.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tm, _ := newTestTokenManager(t, srv.URL, srv.Client(), "tok-expired", "rt-1")
	client := NewClient(tm, srv.Client())

	_, err := client.DoMultipart(context.Background(), http.MethodPost, "/api/custom/upload", []MultipartField{
		{Name: "label", Value: "test"},
		{Name: "file", FilePath: filePath},
	})
	if err == nil {
		t.Fatal("DoMultipart: expected error after double 401, got nil")
	}
	if !errors.Is(err, auth.ErrAuthExpired) {
		t.Fatalf("error = %v, want errors.Is(err, auth.ErrAuthExpired)", err)
	}
	if got := requestAttempts.Load(); got != 2 {
		t.Errorf("requestAttempts = %d, want 2", got)
	}
	if got := refreshAttempts.Load(); got != 1 {
		t.Errorf("refreshAttempts = %d, want 1", got)
	}
}

func TestClient_Logout(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		wantErr    bool
	}{
		{name: "200 OK", statusCode: http.StatusOK, wantErr: false},
		{name: "204 No Content", statusCode: http.StatusNoContent, wantErr: false},
		{name: "500 Internal Server Error", statusCode: http.StatusInternalServerError, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var (
				gotMethod     string
				gotPath       string
				gotSession    string
				gotAuthHeader string
			)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				gotSession = r.Header.Get("Session")
				gotAuthHeader = r.Header.Get("Authorization")
				w.WriteHeader(tc.statusCode)
				if tc.statusCode >= 400 {
					_, _ = w.Write([]byte("logout failed"))
				}
			}))
			defer srv.Close()

			tm, _ := newTestTokenManager(t, srv.URL, srv.Client(), "logout-session-tok", "rt-logout")
			client := NewClient(tm, srv.Client())

			err := client.Logout(context.Background())
			if tc.wantErr && err == nil {
				t.Fatalf("Logout() = nil, want error for status %d", tc.statusCode)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Logout() unexpected error: %v", err)
			}

			if gotMethod != http.MethodGet {
				t.Errorf("method = %q, want %q", gotMethod, http.MethodGet)
			}
			if gotPath != "/api/auth/logout" {
				t.Errorf("path = %q, want %q", gotPath, "/api/auth/logout")
			}
			if gotSession != "logout-session-tok" {
				t.Errorf("Session = %q, want %q", gotSession, "logout-session-tok")
			}
			if gotAuthHeader != "" {
				t.Errorf("Authorization = %q, want empty", gotAuthHeader)
			}
		})
	}
}
