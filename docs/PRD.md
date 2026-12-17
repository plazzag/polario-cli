# Product Requirements Document (PRD): Polario CLI (`polario`)

- **Repository:** `https://github.com/plazzag/polario-cli`
- **Binary Name:** `polario`
- **Sprache & Runtime:** Go (Single Static Binary, `CGO_ENABLED=0`)
- **Status:** Draft / Ready for Review
- **Datum:** 16.12.2026

---

## 1. Executive Summary & Vision

`polario` ist das offizielle Command-Line Interface (CLI) für das Polario CMS.
Nutzer übergeben beim Login **ausschließlich die Instanz-URL** (`polario login https://meine-instanz.polario.de`) und melden sich im Browser einmalig per SSO über den Polario OAuth-2.1-Flow (inkl. PKCE) an.

Das CLI verfolgt ein duales Ziel:
1. **Für KI-Agenten (Claude Code, Cline, Cursor, Codex, CI-Agenten):** Eine sofort einsatzbereite, kontextsparende Steuerung des **kompletten Polario CMS** über einfache Shell-Befehle – ohne dass ein MCP-Server in der jeweiligen IDE konfiguriert werden muss.
2. **Für Entwickler, Solution Engineers & Admins:** Schnelle Terminal-Workflows, lokale Datei-Uploads (Multipart Media), Batch-Importe (JSON/CSV) und UNIX-Pipelines (`jq`, Shell-Skripte) über mehrere Polario-Instanzen hinweg.

---

## 2. Warum ein CLI zusätzlich zum MCP-Server?

| Dimension | Reiner MCP-Server | Polario CLI (`polario`) |
|-----------|-------------------|-------------------------|
| **Setup in KI-Tools** | Pro Client/IDE eigene JSON-Config & OAuth-Setup nötig | **Null-Setup:** Einmal `polario login <url>`, jede KI mit Bash-Zugriff kann sofort arbeiten |
| **Token-Effizienz (Context Window)** | Tiefe JSON-RPC-Payloads (`{"data": {...}}`) für jeden Aufruf | **High-Level-Flags** (`polario projects create --title "Event"`) sparen bis zu 80 % Prompt-Tokens |
| **Lokales Dateisystem** | Kein direkter Zugriff auf lokale Binärdateien (Media-Uploads schwierig) | **Nativ:** `polario media upload ./banner.png`, ` --file payload.json`, Stdin/Stdout-Piping |
| **Multi-Instanz / Profile** | Meist fest an eine Instanz-URL pro MCP-Eintrag gebunden | **Beliebig viele Instanzen:** `--profile prod`, `--profile staging`, `POLARIO_PROFILE` |
| **100 % Funktionsabdeckung** | 38 MCP-Tools + 13 Skills + REST-Fallback | **Exakt dieselben 100 %** (dynamisch über `/api/mcp`) **plus** High-Level-Kommandos & Binär-Uploads |

---

## 3. Ziele & Nicht-Ziele

### Ziele (Goals)
- **G-1 (One-Step SSO Login):** Anmeldung nur mit der Instanz-URL (`polario login <instance-url>`) via OAuth 2.1 Authorization Code Flow + PKCE (`S256`) und Dynamic Client Registration (`POST /auth/connect/register`).
- **G-2 (Sorgloses Session-Management):** Automatische, Thread-sichere Erneuerung ablaufender Tokens (`refresh_token`-Rotation vor Ablauf der 15-Minuten-TTL) im Hintergrund.
- **G-3 (Ergonomische Domain-Kommandos):** Sprechende Befehle für die Kern-Domänen von Polario (Projects, Config, Schemes, Accounts, Groups, Calendars, Directories, Keywords, Locations, Media).
- **G-4 (100 % MCP- & CMS-Parität):** Vollständiger Zugriff auf alle MCP-Tools, MCP-Skills (Workflow-Guides), MCP-Prompts, Swagger-Doku und den direkten REST-API-Fallback (`polario api`).
- **G-5 (Echte Datei-Uploads):** Direkter Multipart-Upload lokaler Bilder/Dokumente/Videos in die Polario Media-Bibliothek (`polario media upload`).
- **G-6 (AI-First UX):** Strikte Trennung von `stdout` (reine Nutzdaten / `--json`) und `stderr` (Hinweise, Login-URL, Fehler), deterministische Exit-Codes und ein eingebauter KI-Leitfaden (`polario ai-guide`).

### Nicht-Ziele (Non-Goals)
- **NG-1:** Keine Änderungen am Polario-Backend (`services/auth`, `services/mcp` etc. bleiben unverändert).
- **NG-2:** Keine eigene SAML2-/Passwort-Logik im CLI-Code – die Authentifizierung des Nutzers findet sicher im Browser über Polarios `/auth/connect/authorize` & `/cms` (inkl. SSO) statt.
- **NG-3:** Kein interaktiver Vollbild-TUI-Editor für visuelle Page-Builder-Layouts (hierfür werden strukturierte JSON-Payloads/Dateien und die MCP-Skills genutzt).

---

## 4. Zielgruppen (Personas) & Kern-Workflows

### Persona A: KI-Agent (Cline, Claude Code, Cursor, OpenAI Codex)
- **Kontext:** Die KI wird vom Nutzer beauftragt: *„Erstelle ein neues Event-Projekt für die Jahreskonferenz 2027, lade das Logo `./logo.png` hoch, lege das Farbschema an und importiere die Agenda aus `./agenda.json`.“*
- **Workflow:**
  1. KI führt `polario status --json` oder `polario ai-guide` aus, um Verbindungsstatus, aktive Instanz und Polario-Regeln zu prüfen.
  2. KI lädt bei komplexen Abläufen den passenden Skill (`polario mcp skills get event-bootstrap`).
  3. KI nutzt kurze Domain-Befehle (`polario projects create ...`, `polario media upload ./logo.png`, `polario calendars entries create --file ./agenda.json`) oder bei Spezialfällen `polario mcp call` / `polario api`.

### Persona B: Solution Engineer / Polario Admin
- **Kontext:** Betreut 15 Kunden-Instanzen (Staging & Produktion) und möchte schnell Konfigurationen prüfen, Accounts anlegen oder Daten zwischen Instanzen skripten.
- **Workflow:**
  1. `polario login https://kunde-a.polario.de --name kunde-a`
  2. `polario --profile kunde-a projects list`
  3. `polario --profile kunde-a directories entries list <dir-id> --json | jq ...`

---

## 5. Funktionale Anforderungen (Functional Requirements)

### FR-1: OAuth 2.1 + PKCE Authentifizierung & SSO-Browser-Login
1. **Nur Instanz-URL als Eingabe:**
   - Aufruf: `polario login <instance-url> [--name <profile>] [--no-browser] [--timeout 5m]`
   - URL-Normalisierung: Ergänzt automatisch `https://` (sofern fehlt; `http://` nur für `localhost`/`127.0.0.1`/`::1` erlaubt), entfernt abschließende `/` sowie versehentliche Pfade wie `/cms` oder `/api/mcp`.
2. **Automatische Endpunkt-Discovery:**
   - Abruf von `GET <instance-url>/.well-known/oauth-protected-resource/api/mcp` -> ermittelt `resource` (`<instance-url>/api/mcp`) und `authorization_servers` (`[<instance-url>/auth/connect]`).
   - Abruf von `GET <instance-url>/.well-known/oauth-authorization-server/auth/connect` -> ermittelt `authorization_endpoint`, `token_endpoint`, `registration_endpoint`, `issuer` und `scopes_supported`.
3. **Ephemerer Loopback-Callback & Dynamic Client Registration:**
   - Startet lokalen HTTP-Listener auf `127.0.0.1:0` (`http://127.0.0.1:<port>/callback`).
   - Registriert einen Public Native Client via `POST <registration_endpoint>` (`application_type: "native"`, `token_endpoint_auth_method: "none"`, `grant_types: ["authorization_code", "refresh_token"]`, `response_types: ["code"]`, `scope: "mcp:tools"`, `redirect_uris: ["http://127.0.0.1:<port>/callback"]`).
4. **PKCE & Browser-Consent (inkl. CMS-SSO):**
   - Erzeugt kryptographisch sicheren PKCE `code_verifier` (64 Zeichen) + `S256` `code_challenge` sowie `state`.
   - Öffnet die `authorization_endpoint`-URL im Standard-Browser (und gibt sie immer zusätzlich auf `stderr` aus für Remote-/SSH-Sessions).
   - Im Browser meldet sich der Nutzer bei Bedarf im Polario CMS per SSO an und klickt auf **„Zugriff gewähren“**.
   - Der lokale Callback-Server prüft `state` (Constant-Time) und `iss == issuer`, zeigt im Browser eine saubere Bestätigungsseite an und tauscht den `code` via `POST <token_endpoint>` gegen `access_token` + `refresh_token`.

### FR-2: Token-Lifecycle, Auto-Refresh & Profil-Speicher
1. **Sicherer Profil-Speicher:**
   - Pfad: `~/.config/polario-cli/config.json` (bzw. `os.UserConfigDir()/polario-cli/config.json`, überschreibbar per `POLARIO_CONFIG`).
   - Berechtigungen: Verzeichnis `0700`, Datei `0600`, atomares Schreiben über Temp-File + Rename.
2. **Proaktiver & Reaktiver Token-Refresh:**
   - Vor jedem API-/MCP-Aufruf prüft der `TokenManager` (geschützt per Mutex), ob `expiresAt - 60s <= now`.
   - Falls ja, wird automatisch `POST <token_endpoint>` (`grant_type=refresh_token`) aufgerufen und der **rotierte `refresh_token` sofort atomar gespeichert** (da Polario bei Wiederverwendung eines alten Refresh-Tokens die Session aus Sicherheitsgründen widerruft).
   - Antwortet der Server dennoch mit `401 Unauthorized`, führt das CLI genau **einen** erzwungenen Refresh + Retry durch. Schlägt auch dieser fehl, beendet sich das CLI mit Exit-Code `3` (`Auth Required`).
3. **Profil-Verwaltung:**
   - `polario status`: Zeigt aktives Profil, Instanz-URL, Token-Gültigkeit und prüft live die Verbindung zu `/api/mcp`.
   - `polario profiles list | use <name> | remove <name>`
   - `polario logout [--revoke]`: Löscht lokale Credentials (und ruft bei `--revoke` zusätzlich `GET /api/auth/logout` auf).
   - Auswahl-Priorität: `--profile <name>` Flag > `POLARIO_PROFILE` Env-Var > `activeProfile` aus `config.json`.

### FR-3: High-Level Domain-Kommandos (Mensch & KI)
Die häufigsten CMS-Domänen erhalten prägnante, direkt bedienbare Unterbefehle (alle unterstützen `--json`, `--data '<json>'`, `--file <path>` und `stdin`):

| Domäne | Befehle | Besonderheiten |
|--------|---------|----------------|
| **Projects** | `projects list`, `get <id>`, `create`, `update <id>`, `delete <id>` | Flags z. B. `--title`, `--timezone`, `--start`, `--end`, `--published` |
| **Config & Schemes** | `config get`, `config update`, `schemes list\|get\|create\|update\|delete` | Globale Instanz-Config (Sprachen, Features, Security) & Farbschemata |
| **Accounts & Groups** | `accounts list\|search\|get\|config\|create\|update\|delete`, `groups list\|get\|create\|update\|delete` | Suche per Query/Filter, Account-Meta-Schema (`accounts config`) |
| **Calendars** | `calendars list\|get\|config\|create\|update\|delete`, `calendars entries list\|create\|update`, `calendars book` | Bulk-Erstellung/-Aktualisierung von Agenda-Einträgen aus `--file` |
| **Directories** | `directories list\|get\|config\|create\|update\|delete`, `directories entries list\|create\|update` | Schema-Inspektion (`config`) + Bulk-Einträge aus JSON/CSV |
| **Keywords & Locations** | `keywords list\|search\|create\|update\|delete`, `keywords category update`, `locations list\|get\|create\|update\|delete` | Automatisches Anlegen fehlender Keyword-Kategorien |
| **Media (Dateisystem)** | `media upload <file> [--folder <id>] [--project <id>] [--name <title>]`, `media list\|get\|delete` | **Echter binärer Multipart-Upload** direkt von der lokalen Festplatte via Polario Media-REST-API (`Session: <access_token>`) |
| **Generische Objekte** | `objects list <type>`, `objects search <type>`, `objects get <type> <id>`, `objects delete <type> <id>`, `objects cursor <id> --page <n>` | Einheitlicher Zugriff auf alle Polario-Objekttypen inkl. Cursor-Pagination |

### FR-4: 100 % MCP- & REST-Fallback (Vollständige CMS-Abdeckung)
Damit das CLI bei jedem neuen oder speziellen CMS-Feature sofort 100 % Parität zum MCP-Server und zur Polario REST-API bietet, stellt es folgende Universal-Kommandos bereit:

- **MCP-Discovery & Skills:**
  - `polario mcp instructions` – Gibt die `ServerInstructions` des verbundenen Polario-MCP-Servers aus.
  - `polario mcp skills list` / `polario mcp skills get <name>` – Lädt alle 13+ eingebetteten Polario-Workflow-Skills (z. B. `event-bootstrap`, `directory-content`, `media-assets`, `direct-api-fallback`).
  - `polario mcp prompts list` / `polario mcp prompts get <name> [--arg key=value]...`
  - `polario mcp tools list` / `polario mcp tools describe <tool-name>` – Gibt exaktes JSON-Schema (`inputSchema`, `outputSchema`, `annotations`) eines Tools zurück.
  - `polario mcp call <tool-name> [--data '<json>' | --file <path> | stdin] [--raw] [--envelope]` – Ruft jedes beliebige MCP-Tool auf (auto-wrappt `{"data": ...}` automatisch, sofern nicht `--raw` gesetzt).
- **Direkter REST- & Swagger-Zugriff:**
  - `polario swagger [filter]` – Durchsucht die Polario OpenAPI/Swagger-Spezifikation der Instanz.
  - `polario api <METHOD> <ROUTE> [--data '<json>' | --file <path>] [--multipart key=@file]...` – Ruft jeden beliebigen Polario-REST-Endpunkt auf (JSON über MCP `call_polario_api`, Multipart direkt per HTTP mit `Session`-Header).

### FR-5: AI-Agent- & UNIX-Ergonomie
1. **Striktes `stdout`/`stderr`-Protokoll:**
   - `stdout` enthält **ausschließlich** Nutzdaten (Tabellen/Markdown oder bei `--json` striktes JSON).
   - `stderr` enthält Statusmeldungen, Login-URLs, Token-Refresh-Hinweise und Fehlermeldungen.
2. **Deterministische Exit-Codes:**
   - `0` – Erfolg
   - `1` – Allgemeiner Laufzeit- oder Netzwerkfehler
   - `2` – Ungültige CLI-Argumente / Usage-Fehler
   - `3` – Nicht angemeldet oder Session/Refresh-Token abgelaufen (`polario login <url>` nötig)
   - `4` – MCP-Tool oder Polario-API lieferte fachlichen Fehler (`IsError: true` / HTTP 4xx)
3. **Selbst-Dokumentation für KI-Agenten:**
   - `polario ai-guide` gibt eine kompakte, optimierte Systemanleitung für KI-Agenten aus (empfohlene Befehlsreihenfolge, Exit-Codes, Umgang mit IDs/Pagination/Read-before-Update, Verweis auf `polario mcp skills`).

### FR-6: Bulk- & Batch-Verarbeitung (Massenoperationen)
Das CLI unterstützt native Massendatenverarbeitung für große Datenmengen (z. B. Hunderte oder Tausende Agenda-Sessions, Kontakte, Verzeichniseinträge, Accounts):

1. **Unterstützte Eingabeformate:**
   - JSON-Arrays (`[ {...}, {...} ]`) via `--file <path>` oder `stdin`
   - JSON Lines (`.jsonl`, ein JSON-Objekt pro Zeile)
   - CSV-Dateien via `--csv <path>` mit automatischer Header-Erkennung und Typkonvertierung
2. **Automatisches Chunking (Batching):**
   - Polarios Backend limitiert Bulk-Schreiboperationen (`create_directory_entries`, `create_calendar_entries`, `update_calendar_entries`, `update_directory_entries`) auf maximal 100 Einträge pro Request.
   - Das CLI splittet größere Datenmengen transparent in **100er-Chunks**, sendet diese sequentiell an das Backend und zeigt bei TTY-Nutzung einen Fortschrittsbalken auf `stderr` an.
3. **Fehlertoleranz & Partial Failures:**
   - Bei Bulk-Operationen bricht das CLI standardmäßig nicht beim ersten Fehler ab, sondern verarbeitet alle Chunks und gibt eine strukturierte Zusammenfassung aus:
     ```json
     {
       "total": 500,
       "succeeded": 498,
       "failed": [
         {"index": 42, "item": {...}, "error": "missing field: title"},
         {"index": 187, "item": {...}, "error": "invalid timestamp RFC3339"}
       ]
     }
     ```
   - Flag `--fail-fast` bricht beim ersten fehlerhaften Batch sofort ab.
4. **Massen-Löschung & UNIX-Piping (`--stdin`):**
   - Kommandos wie `polario objects delete <type> --stdin` akzeptieren eine Liste von IDs (eine ID pro Zeile oder ein JSON-Array) über die Standardeingabe, um Piping mit `jq` oder Shell-Skripten zu ermöglichen.


---

## 6. Nicht-funktionale Anforderungen (NFR) & Sicherheit

- **Distribution & Portabilität:**
  - Single Static Binary (`CGO_ENABLED=0`) für `darwin/arm64`, `darwin/amd64`, `linux/amd64`, `linux/arm64`, `windows/amd64`.
  - Release-Automatisierung (GitHub Releases / optional Homebrew-Tap) als eigenes Repository `plazzag/polario-cli`.
- **Performance:**
  - Kaltstart < 15 ms; stateless MCP-Transport (`DisableStandaloneSSE: true`, `MaxRetries: -1`) ohne langlebige Hintergrundprozesse.
  - Konfigurierbarer Request-Timeout (`--timeout`, Standard `30s`; für Login `5m`).
- **Sicherheit:**
  - OAuth 2.1 mit verpflichtendem PKCE (`S256`), Constant-Time `state`-Vergleich und `iss`-Prüfung im Callback.
  - Keine Ausgabe von `access_token` oder `refresh_token` in `stdout`, `stderr`, `status` oder Fehlermeldungen.
  - Credentials liegen lokal ausschließlich mit `0600`-Rechten (atomar geschrieben).
  - Schutz gegen Refresh-Token-Replay durch `sync.Mutex` + sofortige Persistenz vor Rückgabe des neuen Tokens.

---

## 7. Technische Architektur (`plazzag/polario-cli`)

- **Go Module:** `github.com/plazzag/polario-cli` (eigenständig, keine Abhängigkeit auf das private Backend-Monorepo).
- **Kern-Abhängigkeiten:**
  - Go Standard Library (`net/http`, `crypto/rand`, `crypto/sha256`, `encoding/json`, `mime/multipart`, `os/exec`)
  - `github.com/modelcontextprotocol/go-sdk` (offizielles MCP Go SDK für `StreamableClientTransport` & OAuth-Metadata-Typen)
  - `github.com/spf13/cobra` (für saubere Subcommand-Hierarchie, Auto-Help und Shell-Completion für `bash`/`zsh`/`fish`)
- **Paket-Struktur:**
  ```text
  cmd/polario/main.go          # Entry point & Signal-Handling
  internal/config/             # URL-Normalisierung & Profil-/Token-Store (0600, atomic)
  internal/auth/               # OAuth 2.1 Discovery, DCR, PKCE, Loopback-Server, Browser-Open, Refresh
  internal/mcpclient/          # Auto-Refreshing Bearer Transport + Streamable HTTP MCP Client
  internal/mcpbridge/          # Lokale Stdio-MCP-Bridge für Desktop-Hosts
  internal/mcpgateway/         # Streamable HTTP MCP Gateway + OAuth 2.1 Broker (Multi-User / LibreChat)
  internal/rest/               # Direkter REST-Client für Multipart-Media-Uploads & Logout
  internal/cli/                # Cobra-Commands (auth, domain commands, mcp, api, swagger, ai-guide)
  docs/PRD.md                  # Dieses Dokument
  ```

---

## 8. Meilensteine & Abnahmekriterien

### Meilenstein 1: Core Auth, MCP-Client & Universal-Commands (MVP)
- [ ] `polario login <instance-url>` meldet sich per Browser (OAuth 2.1 + PKCE + CMS-SSO) an und speichert das Profil unter `0600`.
- [ ] `polario status`, `polario logout`, `polario profiles list|use|remove` funktionieren mit mehreren Instanzen.
- [ ] Automatischer Token-Refresh (proaktiv + 401-Retry) rotiert und persistiert den `refresh_token` fehlerfrei.
- [ ] `polario ai-guide`, `polario mcp instructions|skills|tools|prompts|call`, `polario api` und `polario swagger` bieten **sofort 100 % Polario-CMS-Abdeckung**.

### Meilenstein 2: High-Level Domain-Kommandos & Lokale Media-Uploads
- [ ] Ergonomische Domain-Commands für `projects`, `config`, `schemes`, `accounts`, `groups`, `calendars`, `directories`, `keywords`, `locations`, `objects`.
- [ ] `polario media upload <file>` lädt lokale Binärdateien per Multipart direkt in Polario hoch.
- [ ] Konsistente Tabellen-Ausgabe für Menschen + `--json` für KI-Agenten/`jq` bei jedem Befehl.

### Meilenstein 3: Distribution & KI-Ökosystem
- [ ] Cross-Compile-Makefile & GitHub Actions Workflow für Releases (`darwin`, `linux`, `windows`).
- [ ] Shell-Completions (`polario completion zsh|bash|fish`) & `README.md` mit KI-Agenten-Setup (Cline / Claude Code / Codex).



