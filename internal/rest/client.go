// Package rest provides a direct HTTP REST client for Polario endpoints that
// authenticate with the Session header rather than MCP Bearer tokens.
package rest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/mcpclient"
)

const defaultHTTPTimeout = 30 * time.Second

// Client performs authenticated direct REST requests against a Polario instance.
type Client struct {
	tokens     *mcpclient.TokenManager
	httpClient *http.Client
	baseURL    string
}

// MultipartField represents a single text or file field in a multipart/form-data request.
type MultipartField struct {
	Name     string
	Value    string // used when FilePath == ""
	FilePath string // used when non-empty: reads file from disk
}

// Response captures the HTTP status code, headers, and raw body of a REST response.
type Response struct {
	StatusCode int
	Headers    http.Header
	Body       []byte
}

// NewClient constructs a REST client backed by the given TokenManager and HTTP client.
// When httpClient is nil, a default client with a 30-second timeout is used.
func NewClient(tokens *mcpclient.TokenManager, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}

	var baseURL string
	if tokens != nil {
		baseURL = strings.TrimRight(tokens.Profile().InstanceURL, "/")
	}

	return &Client{
		tokens:     tokens,
		httpClient: httpClient,
		baseURL:    baseURL,
	}
}

// Logout terminates the current Polario session via GET /api/auth/logout.
// HTTP 200 and 204 responses are treated as success.
func (c *Client) Logout(ctx context.Context) error {
	resp, err := c.do(ctx, http.MethodGet, "/api/auth/logout", "", nil)
	if err != nil {
		return err
	}

	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNoContent {
		return nil
	}

	body := strings.TrimSpace(string(resp.Body))
	if body != "" {
		return fmt.Errorf("rest logout failed with status %d: %s", resp.StatusCode, body)
	}
	return fmt.Errorf("rest logout failed with status %d", resp.StatusCode)
}

// DoMultipart builds a multipart/form-data payload from fields and sends it to route
// using the given HTTP method, authenticating with the Session header and retrying
// once on HTTP 401 after forcing a token refresh.
func (c *Client) DoMultipart(ctx context.Context, method string, route string, fields []MultipartField) (Response, error) {
	if strings.TrimSpace(method) == "" {
		return Response{}, errors.New("rest: HTTP method is required")
	}
	if !strings.HasPrefix(route, "/") {
		return Response{}, fmt.Errorf("rest: route %q must start with /", route)
	}

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)

	for _, field := range fields {
		if field.Name == "" {
			return Response{}, errors.New("rest: multipart field name is required")
		}

		if field.FilePath != "" {
			if err := writeMultipartFile(writer, field.Name, field.FilePath); err != nil {
				return Response{}, err
			}
			continue
		}

		if err := writer.WriteField(field.Name, field.Value); err != nil {
			return Response{}, fmt.Errorf("write multipart field %q: %w", field.Name, err)
		}
	}

	if err := writer.Close(); err != nil {
		return Response{}, fmt.Errorf("close multipart writer: %w", err)
	}

	return c.do(ctx, method, route, writer.FormDataContentType(), buf.Bytes())
}

func writeMultipartFile(writer *multipart.Writer, fieldName, filePath string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("open multipart file %q: %w", filePath, err)
	}
	defer func() { _ = f.Close() }()

	part, err := writer.CreateFormFile(fieldName, filepath.Base(filePath))
	if err != nil {
		return fmt.Errorf("create multipart file field %q: %w", fieldName, err)
	}

	if _, err := io.Copy(part, f); err != nil {
		return fmt.Errorf("copy multipart file %q: %w", filePath, err)
	}

	return nil
}

func (c *Client) do(ctx context.Context, method, route, contentType string, body []byte) (Response, error) {
	if c == nil || c.tokens == nil {
		return Response{}, errors.New("rest: token manager is required")
	}
	if c.baseURL == "" {
		return Response{}, errors.New("rest: instance URL is required")
	}
	if !strings.HasPrefix(route, "/") {
		return Response{}, fmt.Errorf("rest: route %q must start with /", route)
	}

	httpClient := c.httpClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}

	url := c.baseURL + route

	token, err := c.tokens.AccessToken(ctx, false)
	if err != nil {
		return Response{}, err
	}

	resp, err := c.sendOnce(ctx, httpClient, method, url, contentType, body, token)
	if err != nil {
		return Response{}, err
	}

	if resp.StatusCode == http.StatusUnauthorized {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()

		newToken, err := c.tokens.AccessToken(ctx, true)
		if err != nil {
			return Response{}, err
		}

		resp, err = c.sendOnce(ctx, httpClient, method, url, contentType, body, newToken)
		if err != nil {
			return Response{}, err
		}

		if resp.StatusCode == http.StatusUnauthorized {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			return Response{}, fmt.Errorf("rest request unauthorized after token refresh: %w", auth.ErrAuthExpired)
		}
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return Response{}, fmt.Errorf("read rest response body: %w", err)
	}

	return Response{
		StatusCode: resp.StatusCode,
		Headers:    resp.Header.Clone(),
		Body:       respBody,
	}, nil
}

func (c *Client) sendOnce(
	ctx context.Context,
	httpClient *http.Client,
	method string,
	url string,
	contentType string,
	body []byte,
	token string,
) (*http.Response, error) {
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("build rest request: %w", err)
	}

	if body != nil {
		req.ContentLength = int64(len(body))
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Session", token)

	return httpClient.Do(req)
}
