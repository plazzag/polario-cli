# AGENTS.md

Standalone Go CLI (`polario`) and MCP bridge/gateway for managing Polario instances over MCP (Streamable HTTP) and REST.

## Commands & Verification

- **Go toolchain:** Go 1.25 (`go.mod`). Binary builds statically with `CGO_ENABLED=0`.
- **Build:** `make build` (outputs `./bin/polario` with ldflags injected into `internal/version`).
- **Vet:** `make vet` (`go vet ./...`).
- **Test all:** `make test` (`go test -race -count=1 ./...`).
- **Focused test:** `go test -race -count=1 ./internal/<pkg> -run <TestRegex>`.
- **Lint:** `golangci-lint run --timeout=5m` (uses **golangci-lint v2** config in `.golangci.yml`; `gofmt` is under `formatters`).
- **Full CI-equivalent check:**
  ```bash
  go mod verify && go vet ./... && go test -race -count=1 ./... && golangci-lint run --timeout=5m && make build
  ```
- **Releases:** Pushing a `v*` tag triggers `.github/workflows/release.yml` (cross-compiles 5 platforms + `checksums.txt`). `make release-all` builds local unarchived binaries into `dist/`.

## Architecture & Package Boundaries

- `cmd/polario/main.go`: Thin entrypoint; handles `SIGINT`/`SIGTERM` and exits with `cli.Execute(ctx)`.
- `internal/cli`: Cobra command tree (`root.go`) wired through `*App` (injectable `Stdin`/`Stdout`/`Stderr` for tests).
- `internal/config`: Multi-instance profile store (`config.json`, `0700` dir / `0600` atomic temp-file writes) and `NormalizeInstanceURL`.
  - Precedence: `--profile` > `POLARIO_PROFILE` > `activeProfile`. Store path overrides via `POLARIO_CONFIG`.
  - `NormalizeInstanceURL` rejects non-loopback `http://`, userinfo, query strings, and fragments, and strips trailing `/api/mcp`, `/auth/connect`, and `/cms`.
- `internal/auth`: OAuth 2.1 + PKCE S256 login (`Login` / two-phase `StartLogin`), RFC 9728 (`/.well-known/oauth-protected-resource/api/mcp`) + RFC 8414 discovery, RFC 7591 DCR (`application_type: "web"` for non-loopback `https://` redirect URIs, `"native"` otherwise), and token refresh.
- `internal/mcpclient`: Stateless Streamable HTTP MCP client (`DisableStandaloneSSE: true`, `MaxRetries: -1`), `TokenManager`, and `SanitizeTool`.
- `internal/rest`: Direct HTTP client for multipart uploads (`media upload`, `api --multipart`) and `logout --revoke`.
- `internal/bulk`: JSON array / JSONL / stdin / RFC 4180 CSV reader (strips UTF-8 BOM, expands dotted keys like `additionalFields.Speaker`) and sequential 100-item chunk runner (`DefaultChunkSize = 100`).
- `internal/mcpbridge`: Local single-user stdio MCP server (`polario mcp serve`). Registers 8 built-in tools (`polario_status`, `polario_set_environment`, `polario_oauth_start`, `polario_oauth_complete`, `polario_logout`, `polario_mcp_tools`, `polario_mcp_call`, `polario_mcp_skills`) and mirrors upstream tools/skills/prompts. `TryAutoConnect` is non-fatal (5s cap).
- `internal/mcpgateway`: Multi-user Streamable HTTP MCP gateway + OAuth 2.1 broker (`polario mcp serve --http ...`). Persists clients and per-user grants to `gateway-state.json` (atomic `0600`, override via `POLARIO_MCP_STATE_FILE`).

## Non-Obvious Conventions & Gotchas

- **Strict CLI I/O & exit codes (`internal/cli/output.go`):**
  - `stdout` is strictly machine-readable data (`WriteJSON` disables HTML escaping); progress, auth URLs, warnings, and errors go to `stderr`.
  - Exit codes: `0` OK, `1` runtime/network, `2` usage (`NewUsageError`), `3` auth (`NewAuthError`, `config.ErrNotLoggedIn`, `auth.ErrAuthExpired`), `4` domain/API (`NewDomainError`, MCP `IsError: true`, HTTP 4xx, or partial bulk failure).
  - Always wrap Cobra positional arg validators with `wrapArgs(...)` in `internal/cli` so argument errors return exit code `2` instead of `1`.
- **Two-path API routing & auth header difference:**
  - `polario api` (without `--multipart`) routes JSON requests through MCP tool `call_polario_api`.
  - MCP requests authenticate with `Authorization: Bearer <token>`, whereas direct REST (`internal/rest`) authenticates with `Session: <token>`.
- **MCP payload auto-wrapping:** `App.CallMCPTool` wraps payloads in `{"data": ...}` unless `--raw` is set or `"data"` is already present at top level.
- **Rotating refresh tokens:** `mcpclient.TokenManager` serializes refreshes under a mutex, proactively refreshes 60s before expiry, deduplicates concurrent 401 refreshes (`refreshAfter401`), and persists rotated tokens before releasing the lock. `ConnectOptions.Store` and `ConnectOptions.OnRefresh` are mutually exclusive.
- **Upstream schema sanitization:** Always pass upstream `*mcp.Tool` through `mcpclient.SanitizeTool` before `mcp.Server.AddTool` — the MCP Go SDK panics if `InputSchema` or `OutputSchema` is not a valid JSON object schema.
- **`polario mcp serve` mode separation:** Stdio flags (`--no-autoconnect`, `--no-browser`, `--callback-addr`, `--redirect-uri`, `--login-timeout`) and HTTP gateway flags (`--public-url`, `--default-instance`, `--allowed-instances`, `--state-file`) are mutually exclusive. `--public-url` must be an origin without a path prefix (trailing `/mcp` is stripped; auto-derived only for loopback `--http` with a fixed port).
- **Gateway security & runtime invariants (`internal/mcpgateway`):**
  - Store and compare gateway bearer/refresh tokens as SHA-256 hashes in constant time; rotate gateway tokens via atomic CAS (`Store.RotateGrantTokens`).
  - Keep `InstancePolicy.ValidateDiscovery` and `http.Client.CheckRedirect` intact to prevent SSRF/open-redirect via untrusted discovery metadata or upstream redirects.
  - Never log HTTP query strings in gateway middleware (`withRequestLogging`) — they carry OAuth `code` and `state`.
  - Upstream clients run with `MaxRetries: -1`; transport/session failures must evict the cached `grantRuntime` (`shouldEvictRuntimeOnError`) so subsequent requests reconnect.
- **Linter rules (`.golangci.yml`):** `revive` is active — include doc comments on exported symbols and packages, and name unused parameters `_`.
- **Keep user/agent docs in sync:** If CLI commands, flags, or exit codes change, check `internal/cli/cmd_guide.go` (`polario ai-guide`) and `README.md`.

## Testing Notes

- All tests run offline using `httptest.Server` and `t.TempDir()`; no live Polario instance is required.
- CLI tests isolate credentials with `t.Setenv(config.EnvConfig, ...)` and construct commands via `NewRootCmdWithApp(&App{...})`.
- Gateway tests (`gateway_test.go`, `gateway_oauth_conformance_test.go`, `gateway_security_test.go`, `gateway_edge_test.go`) share `mockPolarioInstance` (`mock_polario_test.go`) and `oauth_flow_helper_test.go` — run the full `./internal/mcpgateway` package when touching OAuth or proxy logic.
