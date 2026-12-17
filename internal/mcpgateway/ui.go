package mcpgateway

import (
	"bytes"
	"html/template"
	"net/http"
)

type authorizePageData struct {
	ClientName   string
	TxnID        string
	InstanceURL  string
	ErrorMessage string
	Suggestions  []string
	Restricted   bool
}

type errorPageData struct {
	Title   string
	Message string
}

const authorizePageHTML = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Polario MCP – Connect Instance</title>
  <style>
    :root { color-scheme: light dark; --bg:#f5f7fb; --card:#fff; --border:#d9e1ec; --control-bd:#74849b; --text:#142033; --muted:#4b5c73; --primary:#1558d6; --primary-h:#0e44ad; --badge-tx:#0e44ad; --err-bg:#fff1f2; --err-bd:#fecdd3; --err-tx:#9f1239; --chip:#eef3fb; --chip-h:#dce7fa; }
    @media (prefers-color-scheme: dark) {
      :root { --bg:#0e1420; --card:#161f30; --border:#2a3750; --control-bd:#647899; --text:#edf2f9; --muted:#a1b0c7; --primary:#1d63e8; --primary-h:#1552c8; --badge-tx:#8ab8ff; --err-bg:#36131c; --err-bd:#7f1d35; --err-tx:#fda4af; --chip:#202d45; --chip-h:#2b3c5c; }
    }
    * { box-sizing:border-box; }
    body { margin:0; min-height:100vh; display:flex; align-items:center; justify-content:center; padding:24px; background:var(--bg); color:var(--text); font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,Helvetica,Arial,sans-serif; line-height:1.5; }
    .card { width:100%; max-width:480px; background:var(--card); border:1px solid var(--border); border-radius:14px; padding:28px; box-shadow:0 12px 32px rgba(0,0,0,.08); }
    .badge { display:inline-block; font-size:12px; font-weight:600; letter-spacing:.03em; text-transform:uppercase; color:var(--badge-tx); background:var(--chip); padding:4px 10px; border-radius:999px; margin-bottom:12px; }
    h1 { margin:0 0 8px; font-size:22px; font-weight:700; }
    p.sub { margin:0 0 20px; color:var(--muted); font-size:14px; }
    .error { background:var(--err-bg); border:1px solid var(--err-bd); color:var(--err-tx); border-radius:8px; padding:12px 14px; font-size:14px; margin-bottom:18px; }
    label { display:block; font-size:13px; font-weight:600; margin-bottom:6px; }
    input[type="text"] { width:100%; padding:11px 13px; border:1px solid var(--control-bd); border-radius:8px; background:transparent; color:var(--text); font-size:15px; }
    input[type="text"]:focus-visible { border-color:var(--primary); outline:2px solid var(--primary); outline-offset:1px; }
    .hint { margin:6px 0 0; font-size:12px; color:var(--muted); }
    .actions { display:flex; gap:10px; margin-top:20px; }
    button:focus-visible { outline:2px solid var(--primary); outline-offset:2px; }
    button.primary { flex:1; padding:11px 16px; border:none; border-radius:8px; background:var(--primary); color:#fff; font-size:15px; font-weight:600; cursor:pointer; }
    button.primary:hover { background:var(--primary-h); }
    button.secondary { padding:11px 16px; border:1px solid var(--control-bd); border-radius:8px; background:transparent; color:var(--text); font-size:14px; font-weight:500; cursor:pointer; }
    button.secondary:hover { background:var(--chip); }
    .sugg { margin-top:22px; padding-top:18px; border-top:1px solid var(--border); }
    .sugg-title { font-size:12px; font-weight:600; color:var(--muted); text-transform:uppercase; letter-spacing:.03em; margin:0 0 10px; }
    .chips { display:flex; flex-wrap:wrap; gap:8px; }
    .chips form { max-width:100%; }
    button.chip { border:1px solid var(--control-bd); background:var(--chip); color:var(--text); border-radius:8px; padding:7px 11px; font-size:13px; cursor:pointer; max-width:100%; white-space:nowrap; overflow:hidden; text-overflow:ellipsis; }
    button.chip:hover { background:var(--chip-h); }
  </style>
</head>
<body>
  <main class="card">
    <div class="badge">Polario MCP Gateway</div>
    <h1>Select Polario Instance</h1>
    <p class="sub"><strong>{{ .ClientName }}</strong> wants to connect via Polario SSO (OAuth 2.1). Enter your Polario instance URL.</p>
    {{ if .ErrorMessage }}<div id="form-error" class="error" role="alert">{{ .ErrorMessage }}</div>{{ end }}
    <form method="post" action="/authorize">
      <input type="hidden" name="txn" value="{{ .TxnID }}">
      <label for="instance_url">Polario Instance URL</label>
      <input id="instance_url" name="instance_url" type="text" value="{{ .InstanceURL }}" placeholder="https://my-instance.polario.de" autocomplete="url" aria-describedby="instance-hint{{ if .ErrorMessage }} form-error{{ end }}"{{ if .ErrorMessage }} aria-invalid="true"{{ end }} autofocus required>
      <p id="instance-hint" class="hint">Example: <code>https://staging.polario.de</code>{{ if .Restricted }} (only approved instances allowed){{ end }}</p>
      <div class="actions">
        <button class="primary" type="submit" name="decision" value="allow">Continue to Polario Login</button>
        <button class="secondary" type="submit" name="decision" value="deny" formnovalidate>Cancel</button>
      </div>
    </form>
    {{ if .Suggestions }}
    <div class="sugg">
      <p class="sugg-title">Quick Select</p>
      <div class="chips">
        {{ range .Suggestions }}
        <form method="post" action="/authorize">
          <input type="hidden" name="txn" value="{{ $.TxnID }}">
          <input type="hidden" name="decision" value="allow">
          <button class="chip" type="submit" name="instance_url" value="{{ . }}" title="{{ . }}">{{ . }}</button>
        </form>
        {{ end }}
      </div>
    </div>
    {{ end }}
  </main>
</body>
</html>`

const errorPageHTML = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{{ .Title }}</title>
  <style>
    :root { color-scheme: light dark; --bg:#f5f7fb; --card:#fff; --border:#d9e1ec; --err-tx:#9f1239; --muted:#475569; }
    @media (prefers-color-scheme: dark) {
      :root { --bg:#0e1420; --card:#161f30; --border:#2a3750; --err-tx:#fda4af; --muted:#a1b0c7; }
    }
    * { box-sizing:border-box; }
    body { margin:0; min-height:100vh; display:flex; align-items:center; justify-content:center; padding:24px; background:var(--bg); font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,Helvetica,Arial,sans-serif; }
    .card { max-width:480px; width:100%; background:var(--card); border:1px solid var(--border); border-radius:14px; padding:28px; box-shadow:0 12px 32px rgba(0,0,0,.08); }
    h1 { margin:0 0 10px; font-size:20px; color:var(--err-tx); }
    p { margin:0; font-size:14px; color:var(--muted); line-height:1.5; }
  </style>
</head>
<body>
  <main class="card" role="alert">
    <h1>{{ .Title }}</h1>
    <p>{{ .Message }}</p>
  </main>
</body>
</html>`

var (
	authorizePageTmpl = template.Must(template.New("authorize").Parse(authorizePageHTML))
	errorPageTmpl     = template.Must(template.New("error").Parse(errorPageHTML))
)

func renderAuthorizePage(w http.ResponseWriter, status int, data authorizePageData) {
	var buf bytes.Buffer
	if err := authorizePageTmpl.Execute(&buf, data); err != nil {
		http.Error(w, "failed to render login page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func renderErrorPage(w http.ResponseWriter, status int, title, message string) {
	var buf bytes.Buffer
	if err := errorPageTmpl.Execute(&buf, errorPageData{Title: title, Message: message}); err != nil {
		http.Error(w, message, status)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}
