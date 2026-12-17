package mcpclient

import (
	"bytes"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// SanitizeTool clones t and ensures InputSchema is a valid JSON object schema
// and OutputSchema (if present) is valid JSON so mcp.Server.AddTool never
// panics on unexpected upstream schema shapes.
func SanitizeTool(t *mcp.Tool) *mcp.Tool {
	cloned := *t
	cloned.InputSchema = ensureObjectSchema(t.InputSchema)
	if t.OutputSchema != nil {
		cloned.OutputSchema = sanitizeOutputSchema(t.OutputSchema)
	}
	return &cloned
}

func sanitizeOutputSchema(schema any) any {
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return json.RawMessage(trimmed)
}

func ensureObjectSchema(schema any) any {
	if schema == nil {
		return json.RawMessage(`{"type":"object"}`)
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return json.RawMessage(`{"type":"object"}`)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return json.RawMessage(`{"type":"object"}`)
	}
	if typ, _ := m["type"].(string); typ != "object" {
		m["type"] = "object"
		if fixed, err := json.Marshal(m); err == nil {
			return json.RawMessage(fixed)
		}
		return json.RawMessage(`{"type":"object"}`)
	}
	return json.RawMessage(raw)
}
