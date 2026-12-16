# Polario CLI (`plazzag/polario-cli`) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build the standalone `polario` CLI (`github.com/plazzag/polario-cli`) with OAuth 2.1 + PKCE browser SSO login, auto-refreshing multi-instance profiles, 100% MCP/REST parity, ergonomic domain commands, native binary multipart media uploads, and 100-item auto-chunking bulk processing (JSON/JSONL/CSV/stdin).

**Architecture:** Standalone Go binary (`CGO_ENABLED=0`) using `github.com/spf13/cobra` for CLI hierarchy/completions and `github.com/modelcontextprotocol/go-sdk/mcp` for stateless Streamable HTTP communication with `<instanceURL>/api/mcp` (`DisableStandaloneSSE: true`). Authentication uses Polario's existing OAuth 2.1 server (`/auth/connect`) with Dynamic Client Registration, PKCE `S256`, ephemeral `127.0.0.1:0` loopback callback, and mutex-serialized `refresh_token` rotation. High-level domain commands and bulk runners layer ergonomic flags, CSV/JSONL parsing, and 100er-chunking on top of MCP tools, while binary media uploads and optional logout revocation use a thin authenticated REST client (`Session: <access_token>`).

**Tech Stack:** Go 1.25+, Go standard library (`net/http`, `crypto/rand`, `crypto/sha256`, `encoding/json`, `encoding/csv`, `mime/multipart`, `os/exec`, `text/tabwriter`), `github.com/modelcontextprotocol/go-sdk`, `github.com/spf13/cobra`.

**Spec:** `/Users/m.moeller/.cline/worktrees/polario-cli/docs/PRD.md`

---

## Global Constraints

- **Standalone repository:** Module path is `github.com/plazzag/polario-cli`. Zero dependency on `git.plazz.net/repos/sandmann/backend`.
- **Zero backend changes:** Must work out-of-the-box against existing Polario instances:
  - Protected resource metadata: `GET /.well-known/oauth-protected-resource/api/mcp`
  - Auth server metadata: `GET /.well-known/oauth-authorization-server/auth/connect` (fallback `<authServer>/.well-known/oauth-authorization-server`)
  - Dynamic Client Registration: `POST /auth/connect/register` (`application_type: "native"`, `token_endpoint_auth_method: "none"`, `grant_types: ["authorization_code", "refresh_token"]`, `scope: "mcp:tools"`, `redirect_uris: ["http://127.0.0.1:<port>/callback"]`)
  - Authorization & Token: `GET /auth/connect/authorize`, `POST /auth/connect/token` (15m access token TTL, rotating single-use refresh tokens)
  - MCP endpoint: `POST /api/mcp` (stateless; `GET /api/mcp` is a status endpoint, so `DisableStandaloneSSE: true` and `MaxRetries: -1` are mandatory)
  - Direct REST auth header: `Session: <access_token>` (used for multipart media uploads & logout)
- **Strict AI/UNIX I/O contract:**
  - `stdout`: strictly machine-readable data (formatted tables/Markdown by default, strict JSON with `--json`).
  - `stderr`: progress, browser login URLs, refresh notices, and error messages.
  - Exit codes: `0` OK, `1` Runtime/Network Error, `2` Usage Error, `3` Auth Required/Expired, `4` MCP/API Domain Error (`IsError: true` or HTTP 4xx).
- **Security:** `0700` config dir, `0600` atomic `config.json`, constant-time `state` check, `iss` validation, never print `accessToken`/`refreshToken` to `stdout` or `stderr`.
- **Testing:** Each core package (`config`, `auth`, `mcpclient`, `bulk`, `rest`) includes isolated unit tests using `net/http/httptest` and `t.TempDir()`.

---

## File Structure

| Path | Responsibility |
|------|----------------|
| `cmd/polario/main.go` | Entry point, OS signal context, exit code propagation |
| `internal/version/version.go` | Build version / commit / date injected via `-ldflags` |
| `internal/config/store.go` | URL normalization, `Profile`/`ConfigFile` models, atomic `0600` persistence, profile resolution |
| `internal/auth/types.go` | OAuth 2.1 metadata, DCR, token, and error DTOs (`ErrAuthExpired`) |
| `internal/auth/discovery.go` | RFC 9728 protected-resource + RFC 8414 auth-server discovery |
| `internal/auth/pkce.go` | RFC 7636 S256 verifier/challenge + random state generation |
| `internal/auth/browser.go` | Cross-platform browser launcher (`open` / `xdg-open` / `rundll32`) |
| `internal/auth/oauth.go` | Ephemeral `127.0.0.1:0` callback server, DCR, browser login, code exchange, token refresh |
| `internal/mcpclient/transport.go` | `TokenManager` (mutex-serialized refresh + atomic save) & `BearerRoundTripper` (single 401 retry) |
| `internal/mcpclient/client.go` | Stateless MCP client wrapper (`Instructions`, `ListTools`, `DescribeTool`, `CallTool`, `ListSkills`, `GetSkill`, `ListPrompts`, `GetPrompt`) |
| `internal/rest/client.go` | Direct HTTP client using `TokenManager` + `Session` header (logout, generic multipart `api`, 401 retry) |
| `internal/rest/media.go` | Multipart binary media upload (`POST /api/media/admin`) |
| `internal/bulk/reader.go` | Unified reader for JSON arrays, `.jsonl`, CSV (header-mapped), and `--stdin` ID lists |
| `internal/bulk/runner.go` | 100-item auto-chunking executor, partial-failure aggregation, `--fail-fast`, stderr progress |
| `internal/cli/output.go` | Exit codes, JSON/table formatters, error-to-exit-code mapping |
| `internal/cli/root.go` | Cobra root command, global flags (`--profile`, `--json`, `--timeout`), shared wiring |
| `internal/cli/cmd_auth.go` | `login`, `logout`, `status`, `profiles` (`list`, `use`, `remove`) |
| `internal/cli/cmd_guide.go` | `ai-guide`, `version`, `completion` |
| `internal/cli/cmd_mcp.go` | `mcp instructions\|skills\|tools\|prompts\|call` |
| `internal/cli/cmd_api.go` | `api` (JSON via MCP + `--multipart` direct), `swagger` |
| `internal/cli/cmd_projects.go` | `projects list\|get\|create\|update\|delete` |
| `internal/cli/cmd_config.go` | `config get\|update`, `schemes list\|get\|create\|update\|delete` |
| `internal/cli/cmd_accounts.go` | `accounts ...`, `groups ...` |
| `internal/cli/cmd_calendars.go` | `calendars ...`, `calendars entries ...` (bulk), `calendars book` |
| `internal/cli/cmd_directories.go` | `directories ...`, `directories entries ...` (bulk) |
| `internal/cli/cmd_taxonomy.go` | `keywords ...`, `locations ...` |
| `internal/cli/cmd_objects.go` | `objects list\|search\|get\|delete\|cursor` (`--stdin` bulk delete) |
| `internal/cli/cmd_media.go` | `media upload\|list\|get\|delete` |
| `Makefile` | `build`, `test`, `vet`, `release-all` cross-compilation |
| `.github/workflows/ci.yml` & `release.yml` | CI tests/vet + tagged GitHub Release binaries |
| `README.md` | Quickstart, SSO login, commands, bulk examples, AI agent guide |

---

## Milestone 1: Core Auth, MCP-Client & Universal Commands (MVP)

### Task 1: Project Scaffolding & Output Contract

**Files:**
- Modify: `go.mod` (set module to `github.com/plazzag/polario-cli`, add `github.com/modelcontextprotocol/go-sdk` & `github.com/spf13/cobra`)
- Create: `.gitignore`, `Makefile`, `internal/version/version.go`, `internal/cli/output.go`, `cmd/polario/main.go`

- [ ] **Step 1: Initialize module & dependencies**
  - Update `go.mod` to `module github.com/plazzag/polario-cli` and add `github.com/modelcontextprotocol/go-sdk` and `github.com/spf13/cobra`.
  - Create `.gitignore` (`bin/`, `dist/`, `.DS_Store`, `*.test`, `coverage.out`).
  - Create `Makefile` with `build`, `test` (`go test -race -count=1 ./...`), and `vet` (`go vet ./...`).
- [ ] **Step 2: Create `internal/version/version.go` and `internal/cli/output.go`**
  - `version`: `Version = "dev"`, `Commit = "none"`, `Date = "unknown"`.
  - `output.go`: `ExitOK=0`, `ExitError=1`, `ExitUsage=2`, `ExitAuth=3`, `ExitDomainError=4`, `WriteJSON(w, v)`, `WriteTable(w, headers, rows)`, `ExitCodeForError(err)`.
- [ ] **Step 3: Create `cmd/polario/main.go` stub & verify build**
  - Wire `signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)` to `cli.Execute(ctx)`.
  - Run: `go build -o ./bin/polario ./cmd/polario && ./bin/polario version` -> exit 0.

---

### Task 2: Profile & Credential Store

**Files:**
- Create: `internal/config/store.go`, `internal/config/store_test.go`

**Interfaces:**
```go
const (
	EnvProfile = "POLARIO_PROFILE"
	EnvConfig  = "POLARIO_CONFIG"
)
var ErrNotLoggedIn = errors.New("not logged in")

type Profile struct {
	AccessToken           string `json:"accessToken"`
	AuthorizationEndpoint string `json:"authorizationEndpoint"`
	ClientID              string `json:"clientId"`
	ExpiresAt             int64  `json:"expiresAt"`
	InstanceURL           string `json:"instanceUrl"`
	Issuer                string `json:"issuer"`
	Name                  string `json:"name"`
	RefreshToken          string `json:"refreshToken,omitempty"`
	RegistrationEndpoint  string `json:"registrationEndpoint"`
	Resource              string `json:"resource"`
	Scope                 string `json:"scope"`
	TokenEndpoint         string `json:"tokenEndpoint"`
}

func DefaultStore() (*Store, error)
func NewStore(path string) *Store
func NormalizeInstanceURL(raw string) (string, error)
func DefaultProfileName(instanceURL string) string
func (s *Store) Load() (ConfigFile, error)
func (s *Store) Save(cfg ConfigFile) error
func (s *Store) ResolveProfile(override string) (Profile, error)
func (s *Store) UpsertProfile(profile Profile, makeActive bool) error
func (s *Store) SetActive(name string) error
func (s *Store) DeleteProfile(name string) error
```

- [ ] **Step 1: Write unit tests (`internal/config/store_test.go`)**
  - Test `NormalizeInstanceURL` (bare host -> `https://`, strips `/cms`, `/api/mcp`, trailing `/`, allows `http://localhost` & `http://127.0.0.1`, rejects `http://prod.example.com`, userinfo, fragments).
  - Test `Save`/`Load` atomic write & `0600` file permissions in `t.TempDir()`.
  - Test `ResolveProfile` precedence (`override` > `POLARIO_PROFILE` > `ActiveProfile` > `ErrNotLoggedIn`) and `DeleteProfile`.
- [ ] **Step 2: Implement `internal/config/store.go`**
  - Atomic `Save`: `os.MkdirAll(dir, 0o700)`, temp file `0o600`, `Sync()`, `Close()`, `os.Rename`.
- [ ] **Step 3: Verify**
  - Run: `go test -race -v ./internal/config/...` -> PASS.

---

### Task 3: OAuth 2.1 + PKCE Discovery, DCR, Browser Login & Refresh

**Files:**
- Create: `internal/auth/types.go`, `discovery.go`, `pkce.go`, `browser.go`, `oauth.go`
- Create: `internal/auth/oauth_test.go`

**Interfaces:**
```go
var ErrAuthExpired = errors.New("authentication expired")

func Discover(ctx context.Context, httpClient *http.Client, instanceURL string) (DiscoveryResult, error)
func Login(ctx context.Context, httpClient *http.Client, instanceURL string, opts LoginOptions) (DiscoveryResult, string, TokenResult, error)
func Refresh(ctx context.Context, httpClient *http.Client, tokenEndpoint, clientID, resource, refreshToken string) (TokenResult, error)
func OpenBrowser(rawURL string) error
```

- [ ] **Step 1: Write unit tests (`internal/auth/oauth_test.go`)**
  - Mock `httptest.Server` implementing `/.well-known/oauth-protected-resource/api/mcp`, `/.well-known/oauth-authorization-server/auth/connect`, `POST /auth/connect/register` (HTTP 201 + `client_id`), and `POST /auth/connect/token` (verifies S256 `code_verifier`, `redirect_uri`, `resource`, tests `refresh_token` rotation & `invalid_grant` -> `ErrAuthExpired`).
  - Test full `Login` flow with `NoBrowser: true` by hitting the loopback `/callback` from `OnAuthURL`, including `state` mismatch and `iss` mismatch rejection.
- [ ] **Step 2: Implement `types.go`, `discovery.go`, `pkce.go`, `browser.go`, `oauth.go`**
  - `pkce.go`: 48 random bytes (`base64.RawURLEncoding` = 64 chars) + SHA-256 `S256` challenge; 32 random bytes for `state`.
  - `oauth.go`: ephemeral `127.0.0.1:0` listener, DCR (`token_endpoint_auth_method: "none"`), constant-time `state` check, `iss == discovery.Issuer` check, clean HTML callback page, code exchange, and refresh.
- [ ] **Step 3: Verify**
  - Run: `go test -race -v ./internal/auth/...` -> PASS.

---

### Task 4: Auto-Refreshing MCP Streamable HTTP Client

**Files:**
- Create: `internal/mcpclient/transport.go`, `internal/mcpclient/client.go`
- Create: `internal/mcpclient/transport_test.go`

**Interfaces:**
```go
func NewTokenManager(store *config.Store, profile config.Profile, httpClient *http.Client) *TokenManager
func (tm *TokenManager) AccessToken(ctx context.Context, forceRefresh bool) (string, error)
func (tm *TokenManager) Profile() config.Profile

func Connect(ctx context.Context, store *config.Store, profile config.Profile, timeout time.Duration) (*Client, error)
func (c *Client) Close() error
func (c *Client) Instructions() string
func (c *Client) ServerInfo() *mcp.Implementation
func (c *Client) ListTools(ctx context.Context) ([]*mcp.Tool, error)
func (c *Client) DescribeTool(ctx context.Context, name string) (*mcp.Tool, error)
func (c *Client) CallTool(ctx context.Context, name string, arguments map[string]any) (*mcp.CallToolResult, error)
func (c *Client) ListSkills(ctx context.Context) ([]*mcp.Resource, error)
func (c *Client) GetSkill(ctx context.Context, name string) (string, error)
func (c *Client) ListPrompts(ctx context.Context) ([]*mcp.Prompt, error)
func (c *Client) GetPrompt(ctx context.Context, name string, args map[string]string) (*mcp.GetPromptResult, error)
func (c *Client) TokenManager() *TokenManager
```

- [ ] **Step 1: Write unit tests (`internal/mcpclient/transport_test.go`)**
  - Test proactive refresh within 60s of `ExpiresAt` persists rotated `RefreshToken` to `config.Store`.
  - Test concurrent `AccessToken` calls serialize under `sync.Mutex` (only 1 refresh HTTP request).
  - Test `BearerRoundTripper` buffers body and retries POST **once** on HTTP `401` after forced refresh; returns `auth.ErrAuthExpired` if retry still gets `401`.
- [ ] **Step 2: Implement `transport.go` and `client.go`**
  - `StreamableClientTransport{Endpoint: profile.Resource, HTTPClient: authedClient, DisableStandaloneSSE: true, MaxRetries: -1}`.
  - Paginate `ListTools`, `ListResources` (filter `polario://skills/`), and `ListPrompts` via `NextCursor`.
- [ ] **Step 3: Verify**
  - Run: `go test -race -v ./internal/mcpclient/...` -> PASS.

---

### Task 5: Root CLI, Auth Commands & Universal MCP/REST/Swagger Commands (MVP Complete)

**Files:**
- Create: `internal/rest/client.go`
- Create: `internal/cli/root.go`, `cmd_auth.go`, `cmd_guide.go`, `cmd_mcp.go`, `cmd_api.go`

- [ ] **Step 1: Implement `internal/rest/client.go`**
  - Direct HTTP helper backed by `*mcpclient.TokenManager`, sending `Session: <access_token>` (with single 401 refresh+retry) for `Logout` (`GET /api/auth/logout`) and generic `--multipart` API calls.
- [ ] **Step 2: Implement `internal/cli/root.go`, `cmd_auth.go`, `cmd_guide.go`**
  - Persistent global flags: `--profile`, `--json`, `--timeout` (default `30s`).
  - `login <instance-url> [--name <profile>] [--no-browser] [--timeout 5m]`: prints authorize URL + SSO hint to `stderr`, persists profile, prints redacted summary to `stdout`.
  - `status`, `logout [--revoke]`, `profiles list|use|remove`.
  - `ai-guide`: prints concise AI-agent onboarding guide (workflow, exit codes, `{"data": ...}`, ObjectIDs, `mcp skills`).
- [ ] **Step 3: Implement `internal/cli/cmd_mcp.go` and `cmd_api.go`**
  - `mcp instructions`, `mcp skills list|get <name>`, `mcp prompts list|get <name> [--arg k=v]...`, `mcp tools list|describe <name>`.
  - `mcp call <tool> [--data '<json>' | --file <path> | stdin] [--raw] [--envelope]`: auto-wraps `{"data": ...}` unless `--raw` or `"data"` already present; exits `ExitDomainError (4)` when `result.IsError == true`.
  - `api <METHOD> <ROUTE> [--data|--file|--multipart key=@path]...` & `swagger [filter]`.
- [ ] **Step 4: Verify MVP**
  - Run: `make build && make test && make vet`
  - Smoke checks: `./bin/polario --help`, `./bin/polario ai-guide`, `POLARIO_CONFIG=/tmp/empty.json ./bin/polario status` (exit 3).

---

## Milestone 2: Bulk Engine, High-Level Domain Commands & Binary Media Uploads

### Task 6: Bulk Processing Engine (JSON / JSONL / CSV + 100er Auto-Chunking)

**Files:**
- Create: `internal/bulk/reader.go`, `internal/bulk/runner.go`
- Create: `internal/bulk/bulk_test.go`

**Interfaces:**
```go
const DefaultChunkSize = 100

type Failure struct {
	Index int            `json:"index"`
	Item  map[string]any `json:"item,omitempty"`
	Error string         `json:"error"`
}

type Summary struct {
	Total     int       `json:"total"`
	Succeeded int       `json:"succeeded"`
	Failed    []Failure `json:"failed"`
}

type RunOptions struct {
	ChunkSize  int // default 100
	FailFast   bool
	OnProgress func(processed, total int)
}

func ReadItems(filePath string, csvPath string, stdin io.Reader) ([]map[string]any, error)
func ReadIDs(stdin io.Reader) ([]string, error) // newline-separated IDs or JSON string array
func RunChunks(ctx context.Context, items []map[string]any, opts RunOptions, fn func(ctx context.Context, chunk []map[string]any) (succeeded int, failures []Failure, err error)) Summary
```

- [ ] **Step 1: Write unit tests (`internal/bulk/bulk_test.go`)**
  - Test `ReadItems` for JSON array, `.jsonl` (multiple lines, ignoring blank lines), and CSV (header-mapped, dotted nested keys e.g. `additionalFields.Speaker`, boolean/number/array parsing).
  - Test `ReadIDs` for newline-delimited IDs (piped from `jq -r`) and JSON string arrays.
  - Test `RunChunks` splits 250 items into chunks of `100, 100, 50`, aggregates partial failures with original global indices, and stops early when `FailFast: true`.
- [ ] **Step 2: Implement `reader.go` and `runner.go`**
  - Support `--file` (auto-detects JSON array vs `.jsonl`), `--csv` (RFC 4180 CSV with UTF-8 BOM stripping), and `stdin` fallback.
  - Emit progress to `stderr` via `OnProgress` without polluting `stdout`.
- [ ] **Step 3: Verify**
  - Run: `go test -race -v ./internal/bulk/...` -> PASS.

---

### Task 7: High-Level Domain Commands

**Files:**
- Create: `internal/cli/cmd_projects.go`, `cmd_config.go`, `cmd_accounts.go`, `cmd_calendars.go`, `cmd_directories.go`, `cmd_taxonomy.go`, `cmd_objects.go`

- [ ] **Step 1: Implement `projects`, `config`, `schemes`, `objects` commands**
  - `projects list|get <id>|create|update <id>|delete <id>` (ergonomic flags `--title`, `--timezone`, `--start`, `--end`, `--published`, plus `--data`/`--file` override).
  - `config get|update` and `schemes list|get|create|update|delete`.
  - `objects list <type> [--project <id>]`, `search <type> --query <q>`, `get <type> <id>`, `delete <type> <id> [--stdin] [--fail-fast]` (bulk delete via `bulk.ReadIDs`), `cursor <cursorId> --page <n>`.
- [ ] **Step 2: Implement `accounts`, `groups`, `keywords`, `locations` commands**
  - `accounts list|search|get|config|create|update|delete` (supporting `--csv`/`--file` bulk creation via `bulk.RunChunks`) and `groups list|get|create|update|delete`.
  - `keywords list|search|create|update|delete`, `keywords category update <id>`, `locations list|get|create|update|delete`.
- [ ] **Step 3: Implement `calendars` & `directories` commands with 100er Bulk-Chunking**
  - `calendars list|get|config|create|update|delete`, `calendars entries list <calId>`, `calendars entries create <calId> --file|--csv [--fail-fast]`, `calendars entries update <calId> --file|--csv [--fail-fast]`, `calendars book`.
  - `directories list|get|config|create|update|delete`, `directories entries list <dirId>`, `directories entries create <dirId> --file|--csv [--fail-fast]`, `directories entries update <dirId> --file|--csv [--fail-fast]`.
  - Automatically inject `calendarId`/`directoryId` into each bulk item if omitted in the CSV/JSON rows, split into 100-item chunks, and merge Polario's `created`/`updated`/`failed` responses into `bulk.Summary`.
- [ ] **Step 4: Verify**
  - Run: `make build && make test && make vet` and check `./bin/polario <domain> --help` for every domain command.

---

### Task 8: Binary Media Upload & Media Management

**Files:**
- Create: `internal/rest/media.go`, `internal/rest/media_test.go`
- Create: `internal/cli/cmd_media.go`

- [ ] **Step 1: Write unit test (`internal/rest/media_test.go`)**
  - Mock `httptest.Server` verifying `POST /api/media/admin` receives valid `multipart/form-data` with file binary contents, filename, optional `folderId`/`projectId`/`name` fields, `Session` header, and 401 refresh+retry.
- [ ] **Step 2: Implement `internal/rest/media.go` & `internal/cli/cmd_media.go`**
  - `polario media upload <file>... [--folder <id>] [--project <id>] [--name <title>]`: streams local files via `multipart.Writer` and outputs created media metadata (ID, URL, mimeType) as table or `--json`.
  - `polario media list|get <id>|delete <id>`: delegates to Polario media endpoints / `objects` tools.
- [ ] **Step 3: Verify**
  - Run: `go test -race -v ./internal/rest/... && make build` -> PASS.

---

## Milestone 3: Distribution, Shell Completions & AI Agent Ecosystem

### Task 9: Cross-Compile Builds, Completions, CI/Release & Documentation

**Files:**
- Modify: `Makefile` (add `release-all` cross-compilation targets for `darwin/arm64`, `darwin/amd64`, `linux/amd64`, `linux/arm64`, `windows/amd64` with `CGO_ENABLED=0` and `-ldflags` version injection)
- Create: `.github/workflows/ci.yml`, `.github/workflows/release.yml`
- Create: `README.md`

- [ ] **Step 1: Add shell completions & cross-compile targets**
  - Verify Cobra's `polario completion bash|zsh|fish|powershell` works out of the box.
  - Add `Makefile` `release-all` target producing `dist/polario_<os>_<arch>` binaries + SHA-256 checksums.
- [ ] **Step 2: Add GitHub Actions CI & Release workflows**
  - `ci.yml`: runs `go vet ./...` and `go test -race -count=1 ./...` on pushes and PRs.
  - `release.yml`: on tag `v*`, builds all 5 platform archives and uploads them to GitHub Releases with checksums.
- [ ] **Step 3: Write `README.md`**
  - Cover installation, `polario login https://<instance>` SSO flow, multi-instance profiles, domain commands, bulk import/export examples (JSON/JSONL/CSV + `jq` piping), binary `media upload`, and a copy-pasteable **AI Agent System Prompt / Setup** for Cline, Claude Code, and Codex.
- [ ] **Step 4: Final verification**
  - Run: `make test && make vet && make release-all`
  - Expected: all tests pass with `-race`, zero `go vet` warnings, all 5 static binaries compile cleanly.

---

## Review Focus

Critical edge cases and invariants covered by tests and review gates:

1. **Refresh token rotation & replay revocation:** `TokenManager` must serialize refresh calls with `sync.Mutex` and atomically persist the rotated `RefreshToken` (`0600` temp + rename) before returning `AccessToken` (covered in Task 4 `transport_test.go`).
2. **Stateless MCP transport:** `StreamableClientTransport.DisableStandaloneSSE: true` and `MaxRetries: -1` so the CLI never attempts SSE on `GET /api/mcp` (which is a status endpoint in Polario).
3. **OAuth callback security:** Constant-time `state` verification, `iss == discovery.Issuer` validation, and exact `127.0.0.1:<port>/callback` match across DCR, `/authorize`, and `/token` (covered in Task 3 `oauth_test.go`).
4. **Bulk chunking & partial failures:** Splitting >100 items into sequential 100-item chunks, preserving original 0-based row indices in `Failure.Index`, handling UTF-8 BOM in CSV, and returning exit code `4` if any items fail while still emitting the complete JSON summary on `stdout` (covered in Task 6 `bulk_test.go`).
5. **AI I/O & secret hygiene:** Never leak `accessToken`/`refreshToken` to `stdout`/`stderr`, keep `stdout` strictly machine-readable (progress/browser URLs/errors strictly on `stderr`), and enforce exit codes `0`/`1`/`2`/`3`/`4`.





