package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/rest"
	"github.com/spf13/cobra"
)

var allowedAPIMethods = map[string]struct{}{
	"GET":    {},
	"POST":   {},
	"PUT":    {},
	"PATCH":  {},
	"DELETE": {},
}

func newAPICmd(app *App) *cobra.Command {
	var (
		dataFlag       string
		fileFlag       string
		multipartFlags []string
	)

	cmd := &cobra.Command{
		Use:   "api <METHOD> <ROUTE>",
		Short: "Call a Polario REST endpoint (JSON via MCP or direct --multipart)",
		Args:  wrapArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			method := strings.ToUpper(strings.TrimSpace(args[0]))
			if _, ok := allowedAPIMethods[method]; !ok {
				return NewUsageError(fmt.Errorf("unsupported HTTP method %q (allowed: GET, POST, PUT, PATCH, DELETE)", args[0]))
			}

			route := strings.TrimSpace(args[1])
			if !strings.HasPrefix(route, "/") {
				return NewUsageError(fmt.Errorf("route %q must start with '/'", route))
			}

			if len(multipartFlags) > 0 {
				if strings.TrimSpace(dataFlag) != "" || strings.TrimSpace(fileFlag) != "" {
					return NewUsageError(errors.New("--multipart cannot be used together with --data or --file"))
				}

				fields, err := parseMultipartFields(multipartFlags)
				if err != nil {
					return err
				}

				callCtx, cancel := app.withTimeout(cmd.Context())
				defer cancel()

				restClient, _, err := app.NewRESTClient(callCtx)
				if err != nil {
					return err
				}

				resp, err := restClient.DoMultipart(callCtx, method, route, fields)
				if err != nil {
					return err
				}

				if err := writeRESTResponse(app, resp); err != nil {
					return err
				}

				if resp.StatusCode >= 400 {
					return NewDomainError(fmt.Errorf("API %s %s failed with HTTP %d", method, route, resp.StatusCode))
				}
				return nil
			}

			body, err := app.ReadJSONObject(dataFlag, fileFlag)
			if err != nil {
				return err
			}

			return callPolarioAPI(cmd.Context(), app, method, route, body)
		},
	}

	cmd.Flags().StringVar(&dataFlag, "data", "", "JSON object request body")
	cmd.Flags().StringVar(&fileFlag, "file", "", "Path to JSON request body file (use - for stdin)")
	cmd.Flags().StringArrayVar(&multipartFlags, "multipart", nil, "Multipart form field (key=value or key=@filepath, repeatable)")

	return cmd
}

func callPolarioAPI(ctx context.Context, app *App, method, route string, body map[string]any) error {
	callCtx, cancel := app.withTimeout(ctx)
	defer cancel()

	client, _, err := app.ConnectMCP(callCtx)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	reqData := map[string]any{
		"method": method,
		"route":  route,
	}
	if len(body) > 0 {
		reqData["body"] = body
	}

	res, err := client.CallTool(callCtx, "call_polario_api", map[string]any{"data": reqData})
	if err != nil {
		return err
	}

	if err := app.PrintToolResult(res, false); err != nil {
		return err
	}

	if statusCode, ok := extractAPIStatusCode(res); ok && statusCode >= 400 {
		return NewDomainError(fmt.Errorf("API %s %s failed with HTTP %d", method, route, statusCode))
	}

	return nil
}

func extractAPIStatusCode(res *mcp.CallToolResult) (int, bool) {
	parsed, ok := parseToolResultJSON(res)
	if !ok {
		return 0, false
	}
	obj, ok := parsed.(map[string]any)
	if !ok {
		return 0, false
	}
	switch v := obj["statusCode"].(type) {
	case float64:
		return int(v), true
	case int:
		return v, true
	default:
		return 0, false
	}
}

func parseMultipartFields(entries []string) ([]rest.MultipartField, error) {
	fields := make([]rest.MultipartField, 0, len(entries))
	for _, entry := range entries {
		k, v, ok := strings.Cut(entry, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, NewUsageError(fmt.Errorf("invalid --multipart %q: expected key=value or key=@filepath", entry))
		}
		if strings.HasPrefix(v, "@") {
			filePath := strings.TrimPrefix(v, "@")
			if strings.TrimSpace(filePath) == "" {
				return nil, NewUsageError(fmt.Errorf("invalid --multipart %q: file path must not be empty", entry))
			}
			fields = append(fields, rest.MultipartField{Name: k, FilePath: filePath})
		} else {
			fields = append(fields, rest.MultipartField{Name: k, Value: v})
		}
	}
	return fields, nil
}

func writeRESTResponse(app *App, resp rest.Response) error {
	trimmed := bytes.TrimSpace(resp.Body)
	if len(trimmed) == 0 {
		if app.JSONOutput {
			return WriteJSON(app.stdout(), map[string]any{"statusCode": resp.StatusCode})
		}
		return nil
	}

	if json.Valid(trimmed) {
		var parsed any
		if err := json.Unmarshal(trimmed, &parsed); err == nil {
			return WriteJSON(app.stdout(), parsed)
		}
	}

	if app.JSONOutput {
		return WriteJSON(app.stdout(), map[string]any{
			"statusCode": resp.StatusCode,
			"body":       string(resp.Body),
		})
	}

	_, err := fmt.Fprintln(app.stdout(), string(resp.Body))
	return err
}

func newSwaggerCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "swagger [filter]",
		Short: "Fetch Polario API Swagger metadata (optionally filtered case-insensitively)",
		Args:  wrapArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			filter := ""
			if len(args) == 1 {
				filter = strings.TrimSpace(args[0])
			}

			if filter == "" {
				return app.CallMCPTool(cmd.Context(), "get_polario_api_swagger", map[string]any{}, true, false)
			}

			callCtx, cancel := app.withTimeout(cmd.Context())
			defer cancel()

			client, _, err := app.ConnectMCP(callCtx)
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()

			res, err := client.CallTool(callCtx, "get_polario_api_swagger", map[string]any{})
			if err != nil {
				return err
			}
			if res.IsError {
				return app.PrintToolResult(res, false)
			}

			return writeFilteredSwagger(app, res.StructuredContent, extractTextContent(res.Content), filter)
		},
	}
}

func writeFilteredSwagger(app *App, structured any, texts []string, filter string) error {
	lowerFilter := strings.ToLower(filter)

	candidate := structured
	if candidate == nil && len(texts) > 0 {
		joined := strings.TrimSpace(strings.Join(texts, "\n"))
		if json.Valid([]byte(joined)) {
			var parsed any
			if err := json.Unmarshal([]byte(joined), &parsed); err == nil {
				candidate = parsed
			}
		}
	}

	if obj, ok := candidate.(map[string]any); ok {
		if paths, ok := obj["paths"].(map[string]any); ok {
			filteredPaths := make(map[string]any)
			for path, spec := range paths {
				if strings.Contains(strings.ToLower(path), lowerFilter) {
					filteredPaths[path] = spec
				}
			}
			return WriteJSON(app.stdout(), map[string]any{
				"filter": filter,
				"paths":  filteredPaths,
			})
		}
	}

	var source string
	if len(texts) > 0 {
		source = strings.Join(texts, "\n")
	} else if structured != nil {
		raw, err := json.MarshalIndent(structured, "", "  ")
		if err != nil {
			return err
		}
		source = string(raw)
	}

	matches := make([]string, 0)
	for _, line := range strings.Split(source, "\n") {
		if strings.Contains(strings.ToLower(line), lowerFilter) {
			matches = append(matches, line)
		}
	}

	if app.JSONOutput {
		return WriteJSON(app.stdout(), map[string]any{
			"filter":  filter,
			"matches": matches,
		})
	}
	if len(matches) == 0 {
		return nil
	}
	_, err := fmt.Fprintln(app.stdout(), strings.Join(matches, "\n"))
	return err
}
