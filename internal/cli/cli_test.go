package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
)

func TestResolveConfigSections(t *testing.T) {
	all, err := resolveConfigSections(nil)
	if err != nil {
		t.Fatalf("resolveConfigSections(nil): %v", err)
	}
	if !reflect.DeepEqual(all, validConfigSections) {
		t.Fatalf("default sections = %v, want %v", all, validConfigSections)
	}

	subset, err := resolveConfigSections([]string{" media ", "features", "media"})
	if err != nil {
		t.Fatalf("resolveConfigSections(subset): %v", err)
	}
	wantSubset := []string{"media", "features"}
	if !reflect.DeepEqual(subset, wantSubset) {
		t.Fatalf("subset = %v, want %v", subset, wantSubset)
	}

	if _, err := resolveConfigSections([]string{"invalidSection"}); ExitCodeForError(err) != ExitUsage {
		t.Fatalf("invalid section exit code = %d (err=%v), want %d", ExitCodeForError(err), err, ExitUsage)
	}

	if _, err := resolveConfigSections([]string{"   "}); ExitCodeForError(err) != ExitUsage {
		t.Fatalf("blank section exit code = %d (err=%v), want %d", ExitCodeForError(err), err, ExitUsage)
	}
}

func TestExtractAPIStatusCode(t *testing.T) {
	res := &mcp.CallToolResult{
		StructuredContent: map[string]any{
			"statusCode": float64(404),
			"body":       map[string]any{"error": "Error.NotFound"},
		},
	}
	code, ok := extractAPIStatusCode(res)
	if !ok || code != 404 {
		t.Fatalf("extractAPIStatusCode(structured) = (%d, %v), want (404, true)", code, ok)
	}

	textRes := &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: `{"statusCode": 200, "body": []}`},
		},
	}
	code, ok = extractAPIStatusCode(textRes)
	if !ok || code != 200 {
		t.Fatalf("extractAPIStatusCode(text) = (%d, %v), want (200, true)", code, ok)
	}

	if _, ok := extractAPIStatusCode(nil); ok {
		t.Fatal("extractAPIStatusCode(nil) = true, want false")
	}
}

func TestMCPServeCommandRegistered(t *testing.T) {
	root := NewRootCmdWithApp(&App{
		Timeout: defaultRequestTimeout,
		Stdin:   strings.NewReader(""),
		Stdout:  &bytes.Buffer{},
		Stderr:  &bytes.Buffer{},
	})

	cmd, _, err := root.Find([]string{"mcp", "serve"})
	if err != nil {
		t.Fatalf("Find(mcp serve): %v", err)
	}
	if cmd == nil || cmd.Name() != "serve" {
		t.Fatalf("found command = %v, want serve", cmd)
	}
	for _, flagName := range []string{
		"http", "public-url", "default-instance", "allowed-instances", "state-file",
		"no-autoconnect", "no-browser", "callback-addr", "redirect-uri", "login-timeout",
	} {
		if cmd.Flags().Lookup(flagName) == nil {
			t.Errorf("mcp serve missing expected flag --%s", flagName)
		}
	}
}

func TestMCPServeHTTPRequiresPublicURLForNonLoopback(t *testing.T) {
	app := &App{
		Timeout: defaultRequestTimeout,
		Stdin:   strings.NewReader(""),
		Stdout:  &bytes.Buffer{},
		Stderr:  &bytes.Buffer{},
	}
	root := NewRootCmdWithApp(app)
	root.SetArgs([]string{"mcp", "serve", "--http", ":8080"})

	err := root.ExecuteContext(context.Background())
	if ExitCodeForError(err) != ExitUsage {
		t.Fatalf("exit code = %d (err=%v), want %d", ExitCodeForError(err), err, ExitUsage)
	}
	if !strings.Contains(err.Error(), "--public-url") {
		t.Errorf("error = %q, expected mention of --public-url", err.Error())
	}
}

func TestUsageValidationErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "groups list missing project", args: []string{"groups", "list"}},
		{name: "calendars entries list missing project", args: []string{"calendars", "entries", "list", "6a280ce18153a033240ccca9"}},
		{name: "config get invalid section", args: []string{"config", "get", "--sections", "unknown"}},
		{name: "media upload conflicting title and name", args: []string{"media", "upload", "a.png", "--title", "A", "--name", "B"}},
		{name: "accounts create conflicting first name flags", args: []string{"accounts", "create", "--first-name", "A", "--firstname", "B"}},
		{name: "accounts create conflicting last name flags", args: []string{"accounts", "create", "--last-name", "A", "--lastname", "B"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			app := &App{
				Timeout: defaultRequestTimeout,
				Stdin:   strings.NewReader(""),
				Stdout:  &bytes.Buffer{},
				Stderr:  &bytes.Buffer{},
			}
			root := NewRootCmdWithApp(app)
			root.SetArgs(tc.args)

			err := root.ExecuteContext(context.Background())
			if err == nil {
				t.Fatalf("expected usage error for %v, got nil", tc.args)
			}
			if got := ExitCodeForError(err); got != ExitUsage {
				t.Fatalf("ExitCodeForError(%v) = %d, want %d", err, got, ExitUsage)
			}
		})
	}
}

type mockMCPState struct {
	lastTool string
	lastArgs map[string]any
}

func startMockMCPServer(t *testing.T) (*httptest.Server, *mockMCPState) {
	t.Helper()
	state := &mockMCPState{}
	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "test-polario-mcp", Version: "1.0.0"}, nil)

	capture := func(req *mcp.CallToolRequest) {
		state.lastTool = req.Params.Name
		state.lastArgs = map[string]any{}
		if len(req.Params.Arguments) > 0 {
			_ = json.Unmarshal(req.Params.Arguments, &state.lastArgs)
		}
	}

	mcpSrv.AddTool(&mcp.Tool{
		Name:        "get_polario_api_swagger",
		Description: "Returns swagger YAML without arguments",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		capture(req)
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "basePath: /api\npaths:\n  /calendar/admin:\n    get:\n  /project/admin:\n    get:\n"},
			},
		}, nil
	})

	mcpSrv.AddTool(&mcp.Tool{
		Name:        "get_configuration",
		Description: "Gets global config sections",
		InputSchema: json.RawMessage(`{"type":"object","required":["data"],"properties":{"data":{"type":"object","required":["sections"]}}}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		capture(req)
		return &mcp.CallToolResult{
			StructuredContent: map[string]any{"media": map[string]any{"scanForViruses": false}},
		}, nil
	})

	mcpSrv.AddTool(&mcp.Tool{
		Name:        "call_polario_api",
		Description: "Calls Polario REST API",
		InputSchema: json.RawMessage(`{"type":"object","required":["data"]}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		capture(req)
		data, _ := state.lastArgs["data"].(map[string]any)
		route, _ := data["route"].(string)
		if strings.Contains(route, "missing") {
			return &mcp.CallToolResult{
				StructuredContent: map[string]any{
					"statusCode": 404,
					"body":       map[string]any{"error": "Error.NotFound"},
				},
			}, nil
		}
		return &mcp.CallToolResult{
			StructuredContent: map[string]any{
				"statusCode": 200,
				"body":       map[string]any{"deleted": true},
			},
		}, nil
	})

	mcpSrv.AddTool(&mcp.Tool{
		Name:        "get_object",
		Description: "Gets object",
		InputSchema: json.RawMessage(`{"type":"object","required":["data"]}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		capture(req)
		return &mcp.CallToolResult{
			StructuredContent: map[string]any{
				"id":    "6a280b9fb1707d2271a15202",
				"title": "Demo",
				"image": "6a280b9c2e25c8cd81dbdbcd",
			},
		}, nil
	})

	mcpSrv.AddTool(&mcp.Tool{
		Name:        "update_project",
		Description: "Updates project",
		InputSchema: json.RawMessage(`{"type":"object","required":["data"]}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		capture(req)
		return &mcp.CallToolResult{
			StructuredContent: map[string]any{"projectId": "6a280b9fb1707d2271a15202"},
		}, nil
	})

	handler := mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server {
		return mcpSrv
	}, &mcp.StreamableHTTPOptions{Stateless: true})

	return httptest.NewServer(handler), state
}

func TestCLICommandsAgainstMockMCPServer(t *testing.T) {
	httpSrv, state := startMockMCPServer(t)
	defer httpSrv.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	store := config.NewStore(cfgPath)
	if err := store.UpsertProfile(config.Profile{
		Name:        "mock",
		InstanceURL: httpSrv.URL,
		Resource:    httpSrv.URL,
		AccessToken: "valid-token",
		ExpiresAt:   time.Now().Add(1 * time.Hour).Unix(),
		Scope:       auth.ScopeMCPTools,
	}, true); err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}
	t.Setenv(config.EnvConfig, cfgPath)

	runCmd := func(args ...string) (string, error) {
		var stdout, stderr bytes.Buffer
		app := &App{
			Timeout: 10 * time.Second,
			Stdin:   strings.NewReader(""),
			Stdout:  &stdout,
			Stderr:  &stderr,
		}
		root := NewRootCmdWithApp(app)
		root.SetArgs(args)
		err := root.ExecuteContext(context.Background())
		return stdout.String(), err
	}

	out, err := runCmd("swagger")
	if err != nil {
		t.Fatalf("swagger: %v", err)
	}
	if state.lastTool != "get_polario_api_swagger" || len(state.lastArgs) != 0 {
		t.Fatalf("swagger called %q with %v, want empty args", state.lastTool, state.lastArgs)
	}
	if !strings.Contains(out, "/calendar/admin") {
		t.Fatalf("swagger output missing /calendar/admin: %q", out)
	}

	out, err = runCmd("swagger", "calendar")
	if err != nil {
		t.Fatalf("swagger calendar: %v", err)
	}
	if len(state.lastArgs) != 0 {
		t.Fatalf("swagger calendar sent args %v, want empty", state.lastArgs)
	}
	if !strings.Contains(out, "/calendar/admin") || strings.Contains(out, "/project/admin") {
		t.Fatalf("swagger filter output unexpected: %q", out)
	}

	if _, err := runCmd("config", "get"); err != nil {
		t.Fatalf("config get: %v", err)
	}
	if state.lastTool != "get_configuration" {
		t.Fatalf("config get called %q", state.lastTool)
	}
	dataMap, _ := state.lastArgs["data"].(map[string]any)
	secs, _ := dataMap["sections"].([]any)
	if len(secs) != len(validConfigSections) {
		t.Fatalf("config get sections len = %d, want %d", len(secs), len(validConfigSections))
	}

	if _, err := runCmd("api", "GET", "/api/project/admin/missing"); ExitCodeForError(err) != ExitDomainError {
		t.Fatalf("api 404 exit code = %d (err=%v), want %d", ExitCodeForError(err), err, ExitDomainError)
	}

	if _, err := runCmd("projects", "delete", "6a280b9fb1707d2271a15202"); err != nil {
		t.Fatalf("projects delete: %v", err)
	}
	if state.lastTool != "call_polario_api" {
		t.Fatalf("projects delete called %q, want call_polario_api", state.lastTool)
	}
	delData, _ := state.lastArgs["data"].(map[string]any)
	if delData["method"] != "DELETE" || delData["route"] != "/api/project/admin/6a280b9fb1707d2271a15202" {
		t.Fatalf("projects delete payload = %v", delData)
	}

	if _, err := runCmd("projects", "update", "6a280b9fb1707d2271a15202", "--title", "Updated Demo"); err != nil {
		t.Fatalf("projects update: %v", err)
	}
	if state.lastTool != "update_project" {
		t.Fatalf("projects update called %q, want update_project", state.lastTool)
	}
	updData, _ := state.lastArgs["data"].(map[string]any)
	if updData["image"] != "6a280b9c2e25c8cd81dbdbcd" {
		t.Fatalf("projects update preserved image = %v, want 6a280b9c2e25c8cd81dbdbcd", updData["image"])
	}
	if updData["title"] != "Updated Demo" {
		t.Fatalf("projects update title = %v, want Updated Demo", updData["title"])
	}
}
