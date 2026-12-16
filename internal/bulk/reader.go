// Package bulk provides multi-format item reading and 100-item auto-chunking execution for Polario CLI bulk operations.
package bulk

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

var utf8BOM = []byte{0xef, 0xbb, 0xbf}

// ReadItems loads bulk items from a JSON/JSONL file, a CSV file, or stdin.
// Specifying "-" for filePath or csvPath reads that format from stdin.
// If both filePath and csvPath are empty, JSON/JSONL is read from stdin.
func ReadItems(filePath string, csvPath string, stdin io.Reader) ([]map[string]any, error) {
	if filePath != "" && csvPath != "" {
		return nil, errors.New("cannot specify both file and csv input")
	}

	if csvPath != "" {
		raw, err := readSource(csvPath, stdin)
		if err != nil {
			return nil, err
		}
		return parseCSVItems(stripUTF8BOM(raw))
	}

	raw, err := readSource(filePath, stdin)
	if err != nil {
		return nil, err
	}
	return parseJSONItems(stripUTF8BOM(raw))
}

// ReadIDs reads a list of IDs from stdin as either a JSON string array
// or newline-delimited IDs (ignoring blank lines).
func ReadIDs(stdin io.Reader) ([]string, error) {
	if stdin == nil {
		return nil, errors.New("stdin reader is nil")
	}

	raw, err := io.ReadAll(stdin)
	if err != nil {
		return nil, fmt.Errorf("read IDs from stdin: %w", err)
	}

	trimmed := bytes.TrimSpace(stripUTF8BOM(raw))
	if len(trimmed) == 0 {
		return []string{}, nil
	}

	if trimmed[0] == '[' {
		var ids []string
		if err := json.Unmarshal(trimmed, &ids); err != nil {
			return nil, fmt.Errorf("decode JSON ID array: %w", err)
		}
		if ids == nil {
			return []string{}, nil
		}
		return ids, nil
	}

	lines := strings.Split(string(trimmed), "\n")
	ids := make([]string, 0, len(lines))
	for _, line := range lines {
		id := strings.TrimSpace(line)
		if id == "" {
			continue
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func readSource(path string, stdin io.Reader) ([]byte, error) {
	if path == "" || path == "-" {
		if stdin == nil {
			return nil, errors.New("stdin reader is nil")
		}
		data, err := io.ReadAll(stdin)
		if err != nil {
			return nil, fmt.Errorf("read stdin: %w", err)
		}
		return data, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read file %q: %w", path, err)
	}
	return data, nil
}

func stripUTF8BOM(b []byte) []byte {
	return bytes.TrimPrefix(b, utf8BOM)
}

func parseJSONItems(raw []byte) ([]map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []map[string]any{}, nil
	}

	switch trimmed[0] {
	case '[':
		var items []map[string]any
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, fmt.Errorf("decode JSON array: %w", err)
		}
		if items == nil {
			return []map[string]any{}, nil
		}
		return items, nil

	case '{':
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		items := make([]map[string]any, 0)
		for {
			var obj map[string]any
			if err := dec.Decode(&obj); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return nil, fmt.Errorf("decode JSON object #%d: %w", len(items)+1, err)
			}
			if obj == nil {
				return nil, fmt.Errorf("decode JSON object #%d: expected object, got null", len(items)+1)
			}
			items = append(items, obj)
		}
		return items, nil

	default:
		return nil, fmt.Errorf("unsupported JSON input: expected '[' or '{', got %q", trimmed[0])
	}
}

func parseCSVItems(raw []byte) ([]map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return []map[string]any{}, nil
	}

	reader := csv.NewReader(bytes.NewReader(raw))
	records, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse CSV: %w", err)
	}
	if len(records) == 0 {
		return []map[string]any{}, nil
	}

	headers := make([]string, len(records[0]))
	hasHeader := false
	for i, h := range records[0] {
		headers[i] = strings.TrimSpace(h)
		if headers[i] != "" {
			hasHeader = true
		}
	}
	if !hasHeader {
		return nil, errors.New("CSV header row is empty")
	}

	items := make([]map[string]any, 0, len(records)-1)
	for rowIdx, row := range records[1:] {
		if isEmptyCSVRow(row) {
			continue
		}

		item := make(map[string]any)
		for colIdx, cell := range row {
			if colIdx >= len(headers) || headers[colIdx] == "" {
				continue
			}
			trimmed := strings.TrimSpace(cell)
			if trimmed == "" {
				continue
			}
			val := coerceCSVValue(cell, trimmed)
			if err := setNestedValue(item, headers[colIdx], val); err != nil {
				return nil, fmt.Errorf("CSV row %d, column %q: %w", rowIdx+2, headers[colIdx], err)
			}
		}
		items = append(items, item)
	}

	return items, nil
}

func isEmptyCSVRow(row []string) bool {
	for _, cell := range row {
		if strings.TrimSpace(cell) != "" {
			return false
		}
	}
	return true
}

func coerceCSVValue(raw, trimmed string) any {
	switch trimmed {
	case "true":
		return true
	case "false":
		return false
	case "null":
		return nil
	}

	if strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{") {
		var parsed any
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
			return parsed
		}
	}

	return raw
}

func setNestedValue(dst map[string]any, key string, val any) error {
	if !strings.Contains(key, ".") {
		dst[key] = val
		return nil
	}

	parts := strings.Split(key, ".")
	cur := dst
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return fmt.Errorf("invalid nested header %q", key)
		}
		if i == len(parts)-1 {
			cur[part] = val
			return nil
		}

		existing, exists := cur[part]
		if !exists {
			next := make(map[string]any)
			cur[part] = next
			cur = next
			continue
		}

		next, ok := existing.(map[string]any)
		if !ok {
			return fmt.Errorf("nested header %q conflicts with scalar key %q", key, part)
		}
		cur = next
	}

	return nil
}
