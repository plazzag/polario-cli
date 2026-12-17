package mcpclient

import (
	"encoding/json"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSanitizeToolPreservesValidNonObjectOutputSchema(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		outputSchema any
		wantType     string
		wantNil      bool
	}{
		{
			name:         "array output schema preserved",
			outputSchema: map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			wantType:     "array",
		},
		{
			name:         "string output schema preserved",
			outputSchema: map[string]any{"type": "string"},
			wantType:     "string",
		},
		{
			name:         "composition output schema without type preserved",
			outputSchema: map[string]any{"oneOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "number"}}},
			wantType:     "",
		},
		{
			name:         "typed nil jsonschema.Schema cleared to nil",
			outputSchema: (*jsonschema.Schema)(nil),
			wantNil:      true,
		},
		{
			name:         "unmarshalable output schema cleared to nil",
			outputSchema: make(chan int),
			wantNil:      true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sanitized := SanitizeTool(&mcp.Tool{
				Name:         "test_tool",
				InputSchema:  map[string]any{"type": "string"},
				OutputSchema: tc.outputSchema,
			})

			// InputSchema must always be normalized to an object schema.
			var inMap map[string]any
			inRaw, err := json.Marshal(sanitized.InputSchema)
			if err != nil {
				t.Fatalf("marshal InputSchema: %v", err)
			}
			if err := json.Unmarshal(inRaw, &inMap); err != nil {
				t.Fatalf("unmarshal InputSchema: %v", err)
			}
			if inMap["type"] != "object" {
				t.Fatalf("InputSchema type = %v, want object", inMap["type"])
			}

			// Verify AddTool accepts the sanitized tool without panicking.
			srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1.0.0"}, nil)
			srv.AddTool(sanitized, nil)

			if tc.wantNil {
				if sanitized.OutputSchema != nil {
					t.Fatalf("OutputSchema = %v, want nil", sanitized.OutputSchema)
				}
				return
			}

			outRaw, err := json.Marshal(sanitized.OutputSchema)
			if err != nil {
				t.Fatalf("marshal OutputSchema: %v", err)
			}
			var outMap map[string]any
			if err := json.Unmarshal(outRaw, &outMap); err != nil {
				t.Fatalf("unmarshal OutputSchema: %v", err)
			}
			gotType, _ := outMap["type"].(string)
			if gotType != tc.wantType {
				t.Fatalf("OutputSchema type = %q, want %q (full schema: %s)", gotType, tc.wantType, outRaw)
			}
		})
	}
}
