package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/bulk"
	"github.com/spf13/cobra"
)

func newObjectsCmd(app *App) *cobra.Command {
	objectsCmd := &cobra.Command{
		Use:   "objects",
		Short: "Generic operations across all Polario object types",
	}

	objectsCmd.AddCommand(
		newObjectsListCmd(app),
		newObjectsSearchCmd(app),
		newObjectsGetCmd(app),
		newObjectsDeleteCmd(app),
		newObjectsCursorCmd(app),
	)

	return objectsCmd
}

func newObjectsListCmd(app *App) *cobra.Command {
	var projectID string

	cmd := &cobra.Command{
		Use:   "list <object-type>",
		Short: "List objects of a given Polario object type",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callListObjects(cmd.Context(), app, args[0], projectID)
		},
	}

	cmd.Flags().StringVar(&projectID, "project", "", "Filter objects by project ID")
	return cmd
}

func newObjectsSearchCmd(app *App) *cobra.Command {
	var (
		query     string
		projectID string
		limit     int
	)

	cmd := &cobra.Command{
		Use:   "search <object-type>",
		Short: "Search objects of a given Polario object type",
		Args:  wrapArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(query) == "" {
				return NewUsageError(errors.New("--query is required"))
			}
			return callSearchObject(cmd.Context(), app, args[0], query, projectID, limit)
		},
	}

	cmd.Flags().StringVar(&query, "query", "", "Search text query")
	cmd.Flags().StringVar(&projectID, "project", "", "Filter search by project ID")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of results")
	return cmd
}

func newObjectsGetCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "get <object-type> <id>",
		Short: "Get a single Polario object by type and ID",
		Args:  wrapArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return callGetObject(cmd.Context(), app, args[0], args[1])
		},
	}
}

func newObjectsDeleteCmd(app *App) *cobra.Command {
	var (
		fromStdin bool
		failFast  bool
	)

	cmd := &cobra.Command{
		Use:   "delete <object-type> [id]",
		Short: "Delete one object by ID or bulk-delete IDs from --stdin",
		Args:  wrapArgs(cobra.RangeArgs(1, 2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			objectType := args[0]

			if fromStdin {
				if len(args) == 2 {
					return NewUsageError(errors.New("cannot specify both positional <id> and --stdin"))
				}
				ids, err := bulk.ReadIDs(app.stdin())
				if err != nil {
					return NewUsageError(err)
				}
				items := make([]map[string]any, 0, len(ids))
				for _, id := range ids {
					items = append(items, map[string]any{
						"objectType": objectType,
						"objectId":   id,
					})
				}
				return runBulkMCPChunks(
					cmd.Context(),
					app,
					items,
					1,
					failFast,
					"delete_object",
					"",
					func(chunk []map[string]any) map[string]any {
						return map[string]any{"data": chunk[0]}
					},
				)
			}

			if len(args) != 2 {
				return NewUsageError(errors.New("object <id> is required unless --stdin is set"))
			}
			return callDeleteObject(cmd.Context(), app, objectType, args[1])
		},
	}

	cmd.Flags().BoolVar(&fromStdin, "stdin", false, "Read object IDs to delete from stdin (newline-delimited or JSON array)")
	cmd.Flags().BoolVar(&failFast, "fail-fast", false, "Stop bulk deletion on first failure")
	return cmd
}

func newObjectsCursorCmd(app *App) *cobra.Command {
	var (
		endpointFlag string
		cursorFlag   string
		page         int
	)

	cmd := &cobra.Command{
		Use:   "cursor <endpoint-or-cursor> [endpoint]",
		Short: "Fetch a page of results from a Polario cursor",
		Args:  wrapArgs(cobra.RangeArgs(1, 2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if page < 0 {
				return NewUsageError(errors.New("--page must be >= 0"))
			}

			payload := map[string]any{
				"page": page,
			}

			if len(args) == 2 {
				payload["cursorId"] = args[0]
				payload["endpoint"] = args[1]
			} else {
				arg := strings.TrimSpace(args[0])
				switch {
				case strings.TrimSpace(endpointFlag) != "":
					payload["cursorId"] = arg
					payload["endpoint"] = strings.TrimSpace(endpointFlag)
				case strings.TrimSpace(cursorFlag) != "":
					payload["cursorId"] = strings.TrimSpace(cursorFlag)
					payload["endpoint"] = arg
				case strings.HasPrefix(arg, "/") || strings.HasPrefix(arg, "http://") || strings.HasPrefix(arg, "https://"):
					payload["endpoint"] = arg
				default:
					payload["cursorId"] = arg
				}
			}

			return app.CallMCPTool(cmd.Context(), "get_cursor_results", payload, false, false)
		},
	}

	cmd.Flags().StringVar(&endpointFlag, "endpoint", "", "Cursor endpoint returned by list_objects or search_object")
	cmd.Flags().StringVar(&cursorFlag, "cursor", "", "Cursor ID override when positional argument is an endpoint")
	cmd.Flags().IntVar(&page, "page", 0, "Zero-based cursor page index")
	return cmd
}

func callListObjects(ctx context.Context, app *App, objectType string, projectID string) error {
	payload := map[string]any{
		"objectType": objectType,
	}
	if strings.TrimSpace(projectID) != "" {
		payload["projectId"] = strings.TrimSpace(projectID)
	}
	return app.CallMCPTool(ctx, "list_objects", payload, false, false)
}

func callGetObject(ctx context.Context, app *App, objectType string, id string) error {
	payload := map[string]any{
		"objectType": objectType,
		"objectId":   id,
	}
	return app.CallMCPTool(ctx, "get_object", payload, false, false)
}

func callDeleteObject(ctx context.Context, app *App, objectType string, id string) error {
	payload := map[string]any{
		"objectType": objectType,
		"objectId":   id,
	}
	return app.CallMCPTool(ctx, "delete_object", payload, false, false)
}

func callSearchObject(ctx context.Context, app *App, objectType string, query string, projectID string, limit int) error {
	filter := map[string]any{
		"objectTypes":  []string{objectType},
		"searchString": query,
	}
	if strings.TrimSpace(projectID) != "" {
		filter["projectIds"] = []string{strings.TrimSpace(projectID)}
	}
	payload := map[string]any{
		"filter": filter,
	}
	if limit > 0 {
		payload["limit"] = limit
	}
	return app.CallMCPTool(ctx, "search_object", payload, false, false)
}

func runBulkMCPChunks(
	ctx context.Context,
	app *App,
	items []map[string]any,
	chunkSize int,
	failFast bool,
	toolName string,
	successKey string,
	buildArgs func(chunk []map[string]any) map[string]any,
) error {
	if len(items) == 0 {
		return WriteJSON(app.stdout(), bulk.Summary{
			Total:     0,
			Succeeded: 0,
			Failed:    []bulk.Failure{},
		})
	}

	client, _, err := app.ConnectMCP(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	batchCtx, cancelBatch := context.WithCancel(ctx)
	defer cancelBatch()

	var authErr error

	summary := bulk.RunChunks(batchCtx, items, bulk.RunOptions{
		ChunkSize: chunkSize,
		FailFast:  failFast,
		OnProgress: func(processed, total int) {
			_, _ = fmt.Fprintf(app.stderr(), "Progress: %d/%d\n", processed, total)
		},
	}, func(chunkCtx context.Context, chunk []map[string]any) (int, []bulk.Failure, error) {
		callCtx, cancel := app.withTimeout(chunkCtx)
		defer cancel()

		res, err := client.CallTool(callCtx, toolName, buildArgs(chunk))
		if err != nil {
			if errors.Is(err, auth.ErrAuthExpired) {
				authErr = err
				cancelBatch()
			}
			return 0, nil, err
		}

		if successKey != "" {
			return parseBulkEntryResponse(res, chunk, successKey)
		}
		if res != nil && res.IsError {
			return 0, nil, toolResultError(res)
		}
		return len(chunk), nil, nil
	})

	if err := WriteJSON(app.stdout(), summary); err != nil {
		return err
	}
	if authErr != nil {
		return authErr
	}
	if len(summary.Failed) > 0 {
		return NewDomainError(fmt.Errorf("%d of %d items failed", len(summary.Failed), summary.Total))
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}

func parseToolResultJSON(res *mcp.CallToolResult) (any, bool) {
	if res == nil {
		return nil, false
	}
	if res.StructuredContent != nil {
		switch v := res.StructuredContent.(type) {
		case map[string]any, []any:
			return v, true
		default:
			raw, err := json.Marshal(v)
			if err == nil {
				var parsed any
				if json.Unmarshal(raw, &parsed) == nil {
					return parsed, true
				}
			}
		}
	}

	texts := extractTextContent(res.Content)
	if len(texts) == 0 {
		return nil, false
	}
	joined := strings.TrimSpace(strings.Join(texts, "\n"))
	if !json.Valid([]byte(joined)) {
		return nil, false
	}
	var parsed any
	if err := json.Unmarshal([]byte(joined), &parsed); err != nil {
		return nil, false
	}
	return parsed, true
}

func parseBulkEntryResponse(
	res *mcp.CallToolResult,
	chunk []map[string]any,
	successKey string,
) (int, []bulk.Failure, error) {
	if res == nil {
		return 0, nil, errors.New("empty MCP tool result")
	}

	parsed, ok := parseToolResultJSON(res)
	if !ok {
		if res.IsError {
			return 0, nil, toolResultError(res)
		}
		return len(chunk), nil, nil
	}

	obj, isMap := parsed.(map[string]any)
	if !isMap {
		if res.IsError {
			return 0, nil, toolResultError(res)
		}
		return len(chunk), nil, nil
	}

	_, hasSuccess := obj[successKey]
	failedRaw, hasFailed := obj["failed"]
	if res.IsError && !hasSuccess && !hasFailed {
		return 0, nil, toolResultError(res)
	}

	var failures []bulk.Failure
	if failedArr, ok := failedRaw.([]any); ok {
		failures = make([]bulk.Failure, 0, len(failedArr))
		for i, entry := range failedArr {
			failures = append(failures, decodeBulkFailure(entry, chunk, i))
		}
	}

	if res.IsError && len(failures) == 0 {
		return 0, nil, toolResultError(res)
	}

	succeeded := 0
	if rawSuccess, exists := obj[successKey]; exists {
		switch v := rawSuccess.(type) {
		case []any:
			succeeded = len(v)
		case float64:
			succeeded = int(v)
		}
	} else if rawSucceeded, exists := obj["succeeded"]; exists {
		if n, ok := rawSucceeded.(float64); ok {
			succeeded = int(n)
		}
	} else {
		succeeded = len(chunk) - len(failures)
		if succeeded < 0 {
			succeeded = 0
		}
	}

	return succeeded, failures, nil
}

func decodeBulkFailure(entry any, chunk []map[string]any, fallbackPos int) bulk.Failure {
	failure := bulk.Failure{Index: -1}

	switch v := entry.(type) {
	case string:
		failure.Error = v
		if fallbackPos >= 0 && fallbackPos < len(chunk) {
			failure.Index = fallbackPos
			failure.Item = chunk[fallbackPos]
		}
		return failure

	case map[string]any:
		if idxVal, ok := v["index"].(float64); ok {
			failure.Index = int(idxVal)
		}
		if failure.Index < 0 {
			failure.Index = findChunkIndexByID(chunk, v)
		}
		if failure.Index >= 0 && failure.Index < len(chunk) {
			failure.Item = chunk[failure.Index]
		} else if itemMap, ok := v["item"].(map[string]any); ok {
			failure.Item = itemMap
		} else if itemMap, ok := v["entry"].(map[string]any); ok {
			failure.Item = itemMap
		} else if itemMap, ok := v["data"].(map[string]any); ok {
			failure.Item = itemMap
		}

		for _, errKey := range []string{"error", "message", "reason"} {
			if msg, ok := v[errKey].(string); ok && strings.TrimSpace(msg) != "" {
				failure.Error = msg
				break
			}
		}
		if failure.Error == "" {
			raw, err := json.Marshal(v)
			if err == nil {
				failure.Error = string(raw)
			} else {
				failure.Error = "item failed"
			}
		}
		return failure

	default:
		raw, err := json.Marshal(entry)
		if err == nil {
			failure.Error = string(raw)
		} else {
			failure.Error = fmt.Sprintf("%v", entry)
		}
		return failure
	}
}

func findChunkIndexByID(chunk []map[string]any, failureObj map[string]any) int {
	for _, key := range []string{"calendarEntryId", "directoryRowId", "id", "objectId"} {
		target, ok := failureObj[key].(string)
		if !ok || strings.TrimSpace(target) == "" {
			continue
		}
		for i, item := range chunk {
			if itemID, ok := item[key].(string); ok && itemID == target {
				return i
			}
		}
	}
	return -1
}

func injectFieldIfMissing(items []map[string]any, key string, value string) {
	for _, item := range items {
		if item == nil {
			continue
		}
		existing, ok := item[key]
		if !ok || existing == nil {
			item[key] = value
			continue
		}
		if s, ok := existing.(string); ok && strings.TrimSpace(s) == "" {
			item[key] = value
		}
	}
}
