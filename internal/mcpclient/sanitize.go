package mcpclient

import (
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// SanitizeTool clones t and guarantees its InputSchema (and OutputSchema if
// present) are valid JSON object schemas so mcp.Server.AddTool never panics on
// unexpected upstream schema shapes.
func SanitizeTool(t *mcp.Tool) *mcp.Tool {
	cloned := *t
	cloned.InputSchema = ensureObjectSchema(t.InputSchema)
	if t.OutputSchema != nil {
		if _, err := json.Marshal(t.OutputSchema); err != nil {
			cloned.OutputSchema = nil
		} else {
			cloned.OutputSchema = ensureObjectSchema(t.OutputSchema)
		}
	}
	return &cloned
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
