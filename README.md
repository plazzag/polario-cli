# Polario CLI (`polario`)

Standalone Go CLI for managing Polario instances via **MCP (Model Context Protocol)** and **REST** — designed for both developers and AI coding agents.

- **Zero-config OAuth 2.1 + PKCE Browser SSO**: One command signs in via your browser (including corporate SSO), registers dynamically, and auto-refreshes rotating tokens.
- **Multi-instance profiles**: Switch cleanly between staging, production, and customer instances.
- **Ergonomic domain commands + 100-item bulk engine**: Import/update agendas, directories, and accounts from JSON, JSONL, or CSV with automatic 100-item chunking.
- **Native binary media uploads**: Stream local files directly to `/api/media/admin` via multipart upload.
- **100% MCP & REST parity**: Every MCP tool, skill, prompt, and REST endpoint is directly accessible.
- **Strict UNIX & AI I/O contract**: Machine-readable data on `stdout` (`--json`), progress/URLs/errors on `stderr`, deterministic exit codes (`0`–`4`).

---

## CLI vs. Direct MCP Server: Differences, Pros & Cons

Polario provides both a native **MCP Server** (`services/mcp`) and this **CLI Tool** (`polario`). While the CLI communicates directly with the MCP server and Polario REST API under the hood, their use cases and developer experiences differ significantly:

### Comparison Matrix

| Feature / Aspect | Native MCP Server | Polario CLI (`polario`) |
|---|---|---|
| **Primary Target** | MCP-native AI hosts (Claude Desktop, Cursor MCP, IDE plugins) | Shell scripts, CI/CD, humans in terminal, and AI agents with Bash access (Cline, Claude Code, Codex) |
| **Setup Overhead** | Requires host-specific JSON config (`claude_desktop_config.json`, `.cline/mcp_settings.json`), process lifetime management, port forwarding | **Zero host config**: Run `polario login <url>` once, then any terminal or AI can run commands immediately |
| **Prompt Token Efficiency** | Low — agent must send deep, nested JSON-RPC structures (`{"data": {"path": ..., "method": ..., "body": ...}}`) | **High (up to 80% token savings)**: Ergonomic flags like `polario projects create --title "Event"` save context window |
| **Local File System Access** | Limited/difficult — binary files often need Base64 encoding inside prompt context, quickly hitting context limits | **Native file streaming**: Direct binary multipart upload (`polario media upload ./banner.png`) without memory blowup |
| **Bulk Data Processing** | Manual — agent must slice, track indices, and handle 100-item batch limits in prompt logic | **Built-in 100-item chunking engine**: Automatically splits large JSON, JSONL, or CSV files into sequential batches with partial failure reporting |
| **Scripting & Automation** | Difficult — cannot be piped in Unix shell pipelines | **Native Unix integration**: Standard `stdout`/`stderr` separation, piping (`polario projects list --json \| jq ...`), deterministic exit codes |
| **Multi-Instance Workflows** | Typically static — one URL per host configuration entry | **Dynamic profiles**: Seamless switching across staging, production, and customer instances (`--profile`, `POLARIO_PROFILE`) |
| **Schema Drift & Coverage** | 100% (the canonical server) | **100% identical**: Dynamically queries tools, skills, prompts, and instructions from the live instance, plus universal `mcp call` and `api` fallback |

### When to use which?

- **Use the Direct MCP Server if:**
  - You are using Claude Desktop or an IDE setup where you prefer the model to see tools auto-injected into its tool-calling sidebar without granting terminal shell execution permissions.
- **Use the Polario CLI if:**
  - **AI Coding Agents (Cline, Claude Code, Cursor, Codex)**: The agent has bash access. The CLI uses dramatically fewer tokens, handles binary uploads cleanly from disk, and provides instant access without editing IDE config files.
  - **CI/CD & DevOps**: Running automated provisioning, configuration checks, or content syncing in GitHub Actions or GitLab CI.
  - **Developers & Admins**: Quick checks, batch CSV imports, media uploads, and multi-tenant management directly from your terminal.

---

## Installation

### Go Install

```bash
go install github.com/plazzag/polario-cli/cmd/polario@latest
```

### Build from Source

```bash
git clone https://github.com/plazzag/polario-cli.git
cd polario-cli
make build
./bin/polario version
```

### Prebuilt Binaries (GitHub Releases)

Download static binaries (`darwin/arm64`, `darwin/amd64`, `linux/amd64`, `linux/arm64`, `windows/amd64`) and `checksums.txt` from [GitHub Releases](https://github.com/plazzag/polario-cli/releases), then verify and place `polario` on your `PATH`.

---

## Quickstart: One-Step OAuth 2.1 + PKCE SSO Login

```bash
polario login https://meine-instanz.polario.de
```

1. Discovers the instance's OAuth 2.1 metadata and performs Dynamic Client Registration.
2. Opens your default browser for Polario / SSO authentication (use `--no-browser` in headless or SSH environments to print the URL instead).
3. Captures the loopback callback on `127.0.0.1` and stores credentials atomically (`0600`) in your user config directory.
4. Automatically refreshes expiring access tokens and rotates refresh tokens transparently on subsequent commands.

Verify connectivity:

```bash
polario status
polario status --json
```

---

## Multi-Instance Profiles

Store and switch between multiple Polario instances:

```bash
# Login with custom profile names
polario login https://staging.polario.de --name staging
polario login https://prod.polario.de --name prod

# Manage profiles
polario profiles list
polario profiles use staging
polario profiles remove staging

# Per-command override (highest precedence)
polario projects list --profile prod

# Environment variable override
export POLARIO_PROFILE=prod
polario status

# Custom credential store path (optional)
export POLARIO_CONFIG=/path/to/config.json

# Log out (add --revoke to also revoke the remote Polario session)
polario logout
polario logout --revoke
```

Precedence: `--profile` flag > `POLARIO_PROFILE` env var > active profile in `config.json`.

---

## Global Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--profile <name>` | active profile | Override the target Polario profile |
| `--json` | `false` | Force machine-readable JSON output on `stdout` |
| `--timeout <duration>` | `30s` | Request timeout (e.g. `60s`, `2m`) |

---

## High-Level Domain Commands

| Command | Operations |
|---------|------------|
| `polario projects` | `list`, `get <id>`, `create [--title --timezone --description --published]`, `update <id> [--title --timezone --description --image --published]`, `delete <id>` |
| `polario config` | `get [--sections <s1,s2,...>]`, `update --data\|--file` |
| `polario schemes` | `list`, `get <id>`, `create`, `update <id>`, `delete <id>` |
| `polario accounts` | `list`, `search --query <q>`, `get <id>`, `config`, `create [--email --first-name --last-name --send-mail \| --file \| --csv]`, `update <id>`, `delete <id>` |
| `polario groups` | `list --project <id>`, `get <id>`, `create [--project <id> --name <title>]`, `update <id>`, `delete <id>` |
| `polario calendars` | `list [--project <id>]`, `get <id>`, `config <id>`, `create`, `update <id>`, `delete <id>`, `entries list <cal-id> --project <id>\|create\|update <cal-id>`, `book` |
| `polario directories` | `list [--project <id>]`, `get <id>`, `config <id>`, `create`, `update <id>`, `delete <id>`, `entries list\|create\|update <dir-id>` |
| `polario keywords` | `list`, `search --query <q>`, `create`, `update <id>`, `delete <id>`, `category update <id>` |
| `polario locations` | `list`, `get <id>`, `create`, `update <id>`, `delete <id>` |
| `polario objects` | `list <type> [--project <id>]`, `search <type> --query <q>`, `get <type> <id>`, `delete <type> <id> [--stdin]`, `cursor <id-or-endpoint> --page <n>` |
| `polario media` | `upload <file>... [--folder <id>] [--project <id>] [--title <title>] [--alt-text <text>] [--description <text>]`, `list [--project <id>]`, `get <id>`, `delete <id>` |

### Common Examples

```bash
# Create a project with ergonomic flags
polario projects create \
  --title "Annual Summit 2026" \
  --timezone "Europe/Berlin" \
  --description "Annual company summit" \
  --json

# Upload one or more local files to the media library
polario media upload ./banner.png ./schedule.pdf --project <project-id> --json

# Inspect custom field definitions before importing entries
polario calendars config <calendar-id> --json
polario directories config <directory-id> --json
```

---

## Bulk Processing & Piping

Bulk commands (`calendars entries create|update`, `directories entries create|update`, `accounts create`) accept:

- `--file <path>`: JSON array (`.json`) or newline-delimited JSON (`.jsonl`), or `-` for `stdin`.
- `--csv <path>`: RFC 4180 CSV with UTF-8 BOM stripping and dotted nested keys (e.g. `additionalFields.Speaker`).
- `--fail-fast`: Stop immediately on the first failed chunk instead of continuing.

Large inputs are automatically split into **100-item chunks** with progress written to `stderr` and a consolidated JSON summary (`total`, `succeeded`, `failed` with original 0-based row indices) written to `stdout`. If any item fails, the CLI still prints the full summary and exits with code `4`.

```bash
# Bulk-create calendar entries from CSV (calendarId is injected automatically)
polario calendars entries create <calendar-id> --csv ./agenda.csv

# Bulk-update directory rows from JSONL with fail-fast
polario directories entries update <directory-id> --file ./speakers.jsonl --fail-fast

# Bulk-create accounts from CSV
polario accounts create --csv ./attendees.csv

# Pipe IDs from jq into bulk delete via --stdin
polario objects list CalendarEntry --project <project-id> --json \
  | jq -r '.[].id' \
  | polario objects delete CalendarEntry --stdin --fail-fast
```

---

## 100% MCP & REST Fallback

Every Polario MCP capability and REST endpoint is directly accessible without waiting for a dedicated subcommand:

```bash
# MCP server instructions, skills, prompts, and tool schemas
polario mcp instructions
polario mcp skills list
polario mcp skills get <skill-name>
polario mcp prompts list
polario mcp prompts get <prompt-name> --arg key=value
polario mcp tools list --json
polario mcp tools describe <tool-name>

# Invoke any MCP tool directly (auto-wraps {"data": ...} unless --raw)
polario mcp call get_configuration
polario mcp call create_project --data '{"title":"Demo"}'
polario mcp call some_tool --file payload.json --raw --envelope

# Direct REST API access (JSON routed via MCP call_polario_api; --multipart sent directly)
polario api GET /api/project/admin
polario api POST /api/media/admin --multipart file=@./logo.png --multipart name=Logo

# Inspect Polario Swagger / OpenAPI routes (optional case-insensitive filter)
polario swagger
polario swagger calendar
```


---

## LibreChat & Stdio MCP Integration (`polario mcp serve`)

The CLI includes a built-in stdio MCP server bridge (`polario mcp serve`). This allows MCP-native chat platforms like **LibreChat**, **Cursor**, and **Claude Desktop** to connect to any Polario environment directly from inside the chat — you define the Polario environment URL in the chat first, and then run the OAuth 2.1 + PKCE SSO flow interactively without pre-authenticating a fixed instance on the host.

### How the In-Chat Flow Works

1. **Starts cleanly without pre-login**: `polario mcp serve` starts immediately even when no profile or `config.json` exists yet.
2. **Define the Polario environment in chat** (`polario_set_environment`): Tell the assistant which Polario instance URL to connect to (e.g. *"Verbinde dich mit https://staging.polario.de"*). Existing valid credentials are reused automatically; otherwise the environment is prepared for OAuth 2.1 login.
3. **Run OAuth 2.1 + PKCE SSO** (`polario_oauth_start` → `polario_oauth_complete`):
   - `polario_oauth_start` requires a defined Polario environment first and returns a clickable `authorizationUrl` directly in the chat.
   - Sign in via Polario SSO in your browser.
   - **Local setups**: The loopback callback (`http://127.0.0.1:<port>/callback`) completes automatically in the background; confirm in chat (`polario_oauth_complete`).
   - **Docker / Remote LibreChat**: If the browser cannot reach `127.0.0.1:<port>` inside the container, copy the full redirect URL from your browser's address bar (`http://127.0.0.1:<port>/callback?code=...&state=...`) and paste it into the chat (`polario_oauth_complete` with `callbackUrl`).
4. **Full Polario tool & skill access**: All upstream Polario tools, skills, and prompts are registered dynamically (`notifications/tools/list_changed`) **and** remain accessible via universal proxy tools (`polario_mcp_tools`, `polario_mcp_call`, `polario_mcp_skills`) for hosts that do not reload tool lists mid-chat.
5. **Switch environments anytime**: Call `polario_set_environment` with another URL or disconnect with `polario_logout`.

### Quickstart with LibreChat

#### 1. Configure `librechat.yaml`

Add `polario` to the `mcpServers` section of your `librechat.yaml` (no pre-login required):

```yaml
mcpServers:
  polario:
    type: stdio
    command: polario
    args:
      - mcp
      - serve
```

To always start clean and require defining the Polario environment in chat on every session start:

```yaml
mcpServers:
  polario:
    type: stdio
    command: polario
    args:
      - mcp
      - serve
      - --no-autoconnect
```

Optional: if you already ran `polario login https://staging.polario.de --name staging` on the host, you can still pre-select a profile with `--profile staging` or `env: { POLARIO_PROFILE: "staging" }`.

#### 2. Docker Deployments (LibreChat in `docker-compose`)

Mount the Linux static `polario` binary (`polario_linux_amd64` / `polario_linux_arm64` from [Releases](https://github.com/plazzag/polario-cli/releases)) and a writable config directory (for persisting profiles created via in-chat OAuth2 login):

```yaml
services:
  api:
    volumes:
      - /usr/local/bin/polario:/usr/local/bin/polario:ro
      - polario_config:/root/.config/polario-cli:rw
    environment:
      - POLARIO_CONFIG=/root/.config/polario-cli/config.json
      - POLARIO_NO_BROWSER=true
      - POLARIO_MCP_NO_AUTOCONNECT=true

volumes:
  polario_config:
```

*(Optional automatic callback in Docker: map a port like `ports: ["18923:18923"]` and set `POLARIO_OAUTH_CALLBACK_ADDR=0.0.0.0:18923` and `POLARIO_OAUTH_REDIRECT_URI=http://127.0.0.1:18923/callback`. Without port mapping, simply paste the browser's redirect URL into the chat.)*

#### 3. Restart LibreChat

```bash
docker compose restart api
# Or for local installations:
npm run backend
```

Enable the **polario** MCP tools in LibreChat, tell the chat your Polario environment URL, sign in via the OAuth 2.1 link shown in chat, and start managing Polario.

#### Built-in `polario mcp serve` Tools & Flags

| Tool | Purpose |
|------|---------|
| `polario_status` | Show current environment, auth state, pending OAuth2 login, and saved profiles |
| `polario_set_environment` | Define or switch the target Polario URL (or saved profile) in chat |
| `polario_oauth_start` | Start OAuth 2.1 + PKCE SSO for the defined environment and return `authorizationUrl` |
| `polario_oauth_complete` | Confirm automatic callback or finish login via pasted `callbackUrl` / `code` |
| `polario_logout` | Disconnect and optionally delete stored credentials |
| `polario_mcp_tools` | List upstream Polario tools or inspect a tool's full JSON schema |
| `polario_mcp_call` | Invoke any upstream Polario MCP tool by name and arguments |
| `polario_mcp_skills` | List or read upstream Polario workflow skills |

Flags: `--no-autoconnect` (`POLARIO_MCP_NO_AUTOCONNECT`), `--no-browser` (`POLARIO_NO_BROWSER`), `--callback-addr` (`POLARIO_OAUTH_CALLBACK_ADDR`), `--redirect-uri` (`POLARIO_OAUTH_REDIRECT_URI`), `--login-timeout` (default `5m`).

---

## Exit Codes

| Code | Meaning |
|------|---------|
| `0` | Success |
| `1` | Runtime or network error |
| `2` | Usage error (invalid flags, arguments, or JSON/CSV input) |
| `3` | Authentication required or expired — run `polario login <instance-url>` |
| `4` | MCP tool domain error (`isError: true`), HTTP `4xx` response, or partial bulk failure |

---

## Shell Completions

Generate completions for `zsh`, `bash`, `fish`, or `powershell`:

```bash
# Zsh
polario completion zsh > "${fpath[1]}/_polario"

# Bash
polario completion bash > /etc/bash_completion.d/polario

# Fish
polario completion fish > ~/.config/fish/completions/polario.fish

# PowerShell
polario completion powershell | Out-String | Invoke-Expression
```

---

## AI Agent Setup / System Prompt

`polario` includes a built-in `polario ai-guide` command and is designed to be used directly by AI coding agents (**Cline**, **Claude Code**, **Cursor**, **Codex**).

Copy and paste the following snippet into your agent's system prompt, `.clinerules`, `CLAUDE.md`, `AGENTS.md`, or `.cursor/rules`:

```markdown
## Polario CLI (`polario`)

You have access to the `polario` CLI for managing Polario instances.

### Operating Rules
1. Always pass `--json` when reading data so `stdout` is strictly valid JSON.
2. Check authentication first with `polario status --json`. If exit code is `3`, stop and ask the user to run `polario login https://<instance-host>`.
3. Before complex mutations, inspect Polario's server rules and domain skills:
   - `polario mcp instructions`
   - `polario mcp skills list` and `polario mcp skills get <name>`
   - `polario mcp tools describe <tool-name>`
4. Prefer high-level domain commands (`projects`, `config`, `schemes`, `accounts`, `groups`, `calendars`, `directories`, `keywords`, `locations`, `objects`, `media upload`).
5. For bulk imports/updates (>1 item), write a JSON/JSONL/CSV file and use `--file` or `--csv` — the CLI auto-chunks into 100-item batches and returns a structured `{total, succeeded, failed}` summary on `stdout`.
6. For endpoints or tools without a dedicated subcommand, use `polario mcp call <tool> --data '<json>'` (auto-wraps `{"data": ...}` unless `--raw`) or `polario api <METHOD> <ROUTE>`.
7. Interpret exit codes strictly: `0` OK, `1` runtime/network error, `2` usage error, `3` auth required/expired, `4` domain/API error (inspect `stdout`/`stderr` details).
8. Never log or expose credential files (`config.json`). Run `polario ai-guide` anytime for a quick reference.
```
