package bulk

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReadItems_RejectsBothFileAndCSV(t *testing.T) {
	_, err := ReadItems("items.json", "items.csv", nil)
	if err == nil {
		t.Fatal("expected error when both filePath and csvPath are provided")
	}
}

func TestReadItems_JSONArray(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "items.json")
	content := "\xef\xbb\xbf" + `[{"id":"507f1f77bcf86cd799439011","title":"Keynote"},{"id":"507f1f77bcf86cd799439012","title":"Workshop"}]`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp file: %v", err)
	}

	items, err := ReadItems(path, "", nil)
	if err != nil {
		t.Fatalf("ReadItems returned error: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d items, want 2", len(items))
	}
	if items[0]["title"] != "Keynote" || items[1]["title"] != "Workshop" {
		t.Fatalf("unexpected items: %#v", items)
	}
}

func TestReadItems_JSONLWithBlankLines(t *testing.T) {
	input := strings.Join([]string{
		"",
		`{"title":"First","published":true}`,
		"   ",
		`{"title":"Second","published":false}`,
		"",
		`{"title":"Third"}`,
		"",
	}, "\n")

	items, err := ReadItems("", "", strings.NewReader(input))
	if err != nil {
		t.Fatalf("ReadItems returned error: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("got %d items, want 3", len(items))
	}
	if items[0]["title"] != "First" || items[0]["published"] != true {
		t.Fatalf("unexpected first item: %#v", items[0])
	}
	if items[1]["title"] != "Second" || items[1]["published"] != false {
		t.Fatalf("unexpected second item: %#v", items[1])
	}
	if items[2]["title"] != "Third" {
		t.Fatalf("unexpected third item: %#v", items[2])
	}
}

func TestReadItems_SingleJSONObject(t *testing.T) {
	t.Run("single line", func(t *testing.T) {
		items, err := ReadItems("-", "", strings.NewReader(`{"title":"Solo","count":1}`))
		if err != nil {
			t.Fatalf("ReadItems returned error: %v", err)
		}
		if len(items) != 1 || items[0]["title"] != "Solo" {
			t.Fatalf("unexpected items: %#v", items)
		}
	})

	t.Run("pretty printed", func(t *testing.T) {
		pretty := "{\n  \"title\": \"Pretty\",\n  \"published\": true\n}\n"
		items, err := ReadItems("", "", strings.NewReader(pretty))
		if err != nil {
			t.Fatalf("ReadItems returned error: %v", err)
		}
		if len(items) != 1 || items[0]["title"] != "Pretty" || items[0]["published"] != true {
			t.Fatalf("unexpected items: %#v", items)
		}
	})
}

func TestReadItems_CSVWithBOMNestedKeysAndCoercion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "entries.csv")

	csvData := "\xef\xbb\xbf" + strings.Join([]string{
		` id , title , published , archived , optional , notes , tags , meta , additionalFields.Speaker , additionalFields.Room , zipCode `,
		`507f1f77bcf86cd799439011,Keynote,true,false,,null,"[""ai"",""go""]","{""level"":2}",Jane Doe,Hall A,00123`,
		`,,,,,,,,,,`,
		`000000000000000000000001,Panel,false,true,extra,,[not-valid-json],,John Smith,,99999`,
	}, "\n")

	if err := os.WriteFile(path, []byte(csvData), 0o600); err != nil {
		t.Fatalf("write temp csv: %v", err)
	}

	items, err := ReadItems("", path, nil)
	if err != nil {
		t.Fatalf("ReadItems returned error: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d items, want 2 (empty row should be skipped)", len(items))
	}

	first := items[0]
	if got := first["id"]; got != "507f1f77bcf86cd799439011" {
		t.Errorf("first.id = %#v, want 24-hex ObjectID string", got)
	}
	if got := first["published"]; got != true {
		t.Errorf("first.published = %#v, want bool true", got)
	}
	if got := first["archived"]; got != false {
		t.Errorf("first.archived = %#v, want bool false", got)
	}
	if _, exists := first["optional"]; exists {
		t.Errorf("first.optional should be omitted when cell is empty, got %#v", first["optional"])
	}
	if val, exists := first["notes"]; !exists || val != nil {
		t.Errorf("first.notes = (%#v, exists=%v), want (nil, true)", val, exists)
	}
	wantTags := []any{"ai", "go"}
	if !reflect.DeepEqual(first["tags"], wantTags) {
		t.Errorf("first.tags = %#v, want %#v", first["tags"], wantTags)
	}
	wantMeta := map[string]any{"level": float64(2)}
	if !reflect.DeepEqual(first["meta"], wantMeta) {
		t.Errorf("first.meta = %#v, want %#v", first["meta"], wantMeta)
	}
	wantAdditional := map[string]any{"Speaker": "Jane Doe", "Room": "Hall A"}
	if !reflect.DeepEqual(first["additionalFields"], wantAdditional) {
		t.Errorf("first.additionalFields = %#v, want %#v", first["additionalFields"], wantAdditional)
	}
	if got := first["zipCode"]; got != "00123" {
		t.Errorf("first.zipCode = %#v, want string \"00123\"", got)
	}

	second := items[1]
	if got := second["id"]; got != "000000000000000000000001" {
		t.Errorf("second.id = %#v, want string \"000000000000000000000001\"", got)
	}
	if got := second["tags"]; got != "[not-valid-json]" {
		t.Errorf("second.tags = %#v, want raw string \"[not-valid-json]\"", got)
	}
	if got := second["zipCode"]; got != "99999" {
		t.Errorf("second.zipCode = %#v, want string \"99999\"", got)
	}
	wantSecondAdditional := map[string]any{"Speaker": "John Smith"}
	if !reflect.DeepEqual(second["additionalFields"], wantSecondAdditional) {
		t.Errorf("second.additionalFields = %#v, want %#v", second["additionalFields"], wantSecondAdditional)
	}
}

func TestReadItems_CSVFromStdin(t *testing.T) {
	csvData := "title,published\nTalk,true\n"
	items, err := ReadItems("", "-", strings.NewReader(csvData))
	if err != nil {
		t.Fatalf("ReadItems returned error: %v", err)
	}
	if len(items) != 1 || items[0]["title"] != "Talk" || items[0]["published"] != true {
		t.Fatalf("unexpected items: %#v", items)
	}
}

func TestReadItems_EmptyAndInvalid(t *testing.T) {
	items, err := ReadItems("", "", strings.NewReader("   \n  "))
	if err != nil {
		t.Fatalf("empty stdin returned error: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("expected 0 items, got %d", len(items))
	}

	if _, err := ReadItems("", "", strings.NewReader("not-json")); err == nil {
		t.Fatal("expected error for invalid JSON input")
	}
}

func TestReadIDs_NewlineDelimited(t *testing.T) {
	input := "\n  507f1f77bcf86cd799439011 \r\n\n507f1f77bcf86cd799439012\n   \n507f1f77bcf86cd799439013\n"
	ids, err := ReadIDs(strings.NewReader(input))
	if err != nil {
		t.Fatalf("ReadIDs returned error: %v", err)
	}
	want := []string{
		"507f1f77bcf86cd799439011",
		"507f1f77bcf86cd799439012",
		"507f1f77bcf86cd799439013",
	}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("got %#v, want %#v", ids, want)
	}
}

func TestReadIDs_JSONArray(t *testing.T) {
	input := "\xef\xbb\xbf" + `["id-1", "id-2", "id-3"]`
	ids, err := ReadIDs(strings.NewReader(input))
	if err != nil {
		t.Fatalf("ReadIDs returned error: %v", err)
	}
	want := []string{"id-1", "id-2", "id-3"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("got %#v, want %#v", ids, want)
	}
}

func TestReadIDs_Empty(t *testing.T) {
	ids, err := ReadIDs(strings.NewReader("  \n\t "))
	if err != nil {
		t.Fatalf("ReadIDs returned error: %v", err)
	}
	if len(ids) != 0 {
		t.Fatalf("expected 0 IDs, got %#v", ids)
	}
}

func makeTestItems(n int) []map[string]any {
	items := make([]map[string]any, n)
	for i := range n {
		items[i] = map[string]any{"idx": i}
	}
	return items
}

func TestRunChunks_250ItemsChunkingAndProgress(t *testing.T) {
	items := makeTestItems(250)
	var chunkSizes []int
	var progress [][2]int

	summary := RunChunks(context.Background(), items, RunOptions{
		OnProgress: func(processed, total int) {
			progress = append(progress, [2]int{processed, total})
		},
	}, func(_ context.Context, chunk []map[string]any) (int, []Failure, error) {
		chunkSizes = append(chunkSizes, len(chunk))
		return len(chunk), nil, nil
	})

	wantSizes := []int{100, 100, 50}
	if !reflect.DeepEqual(chunkSizes, wantSizes) {
		t.Fatalf("chunk sizes = %v, want %v", chunkSizes, wantSizes)
	}
	wantProgress := [][2]int{{100, 250}, {200, 250}, {250, 250}}
	if !reflect.DeepEqual(progress, wantProgress) {
		t.Fatalf("progress = %v, want %v", progress, wantProgress)
	}
	if summary.Total != 250 || summary.Succeeded != 250 || len(summary.Failed) != 0 {
		t.Fatalf("unexpected summary: %#v", summary)
	}

	data, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("marshal summary: %v", err)
	}
	if !strings.Contains(string(data), `"failed":[]`) {
		t.Fatalf("expected failed to marshal as [], got %s", string(data))
	}
}

func TestRunChunks_PartialFailuresAndGlobalIndexMapping(t *testing.T) {
	items := makeTestItems(250)
	call := 0

	summary := RunChunks(context.Background(), items, RunOptions{}, func(_ context.Context, chunk []map[string]any) (int, []Failure, error) {
		call++
		switch call {
		case 1: // global 0..99
			return 98, []Failure{
				{Index: 0, Item: chunk[0], Error: "bad item 0"},
				{Index: 99, Item: chunk[99], Error: "bad item 99"},
			}, nil
		case 2: // global 100..199
			return 99, []Failure{
				{Index: 5, Item: chunk[5], Error: "bad item 105"},
			}, nil
		case 3: // global 200..249
			return 49, []Failure{
				{Index: 49, Item: chunk[49], Error: "bad item 249"},
			}, nil
		default:
			t.Fatalf("unexpected chunk call %d", call)
			return 0, nil, nil
		}
	})

	if summary.Total != 250 {
		t.Fatalf("Total = %d, want 250", summary.Total)
	}
	if summary.Succeeded != 246 {
		t.Fatalf("Succeeded = %d, want 246", summary.Succeeded)
	}
	if len(summary.Failed) != 4 {
		t.Fatalf("len(Failed) = %d, want 4", len(summary.Failed))
	}

	wantIndices := []int{0, 99, 105, 249}
	for i, want := range wantIndices {
		if summary.Failed[i].Index != want {
			t.Errorf("Failed[%d].Index = %d, want %d", i, summary.Failed[i].Index, want)
		}
	}
}

func TestRunChunks_ChunkError(t *testing.T) {
	items := makeTestItems(250)
	call := 0

	summary := RunChunks(context.Background(), items, RunOptions{}, func(_ context.Context, chunk []map[string]any) (int, []Failure, error) {
		call++
		if call == 2 {
			return 0, nil, errors.New("network timeout")
		}
		return len(chunk), nil, nil
	})

	if summary.Total != 250 || summary.Succeeded != 150 || len(summary.Failed) != 100 {
		t.Fatalf("unexpected summary: total=%d succeeded=%d failed=%d", summary.Total, summary.Succeeded, len(summary.Failed))
	}
	if summary.Failed[0].Index != 100 || summary.Failed[99].Index != 199 {
		t.Fatalf("unexpected failed index range: first=%d last=%d", summary.Failed[0].Index, summary.Failed[99].Index)
	}
	if summary.Failed[0].Error != "network timeout" {
		t.Fatalf("unexpected failure error: %q", summary.Failed[0].Error)
	}
}

func TestRunChunks_FailFast(t *testing.T) {
	t.Run("stops on partial failure", func(t *testing.T) {
		items := makeTestItems(250)
		calls := 0

		summary := RunChunks(context.Background(), items, RunOptions{FailFast: true}, func(_ context.Context, chunk []map[string]any) (int, []Failure, error) {
			calls++
			if calls == 1 {
				return 99, []Failure{{Index: 42, Error: "validation error"}}, nil
			}
			return len(chunk), nil, nil
		})

		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
		if summary.Succeeded != 99 || len(summary.Failed) != 1 || summary.Failed[0].Index != 42 {
			t.Fatalf("unexpected summary: %#v", summary)
		}
	})

	t.Run("stops on chunk error", func(t *testing.T) {
		items := makeTestItems(250)
		calls := 0

		summary := RunChunks(context.Background(), items, RunOptions{FailFast: true}, func(_ context.Context, chunk []map[string]any) (int, []Failure, error) {
			calls++
			return 0, nil, errors.New("boom")
		})

		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
		if summary.Succeeded != 0 || len(summary.Failed) != 100 {
			t.Fatalf("unexpected summary: succeeded=%d failed=%d", summary.Succeeded, len(summary.Failed))
		}
	})
}

func TestRunChunks_ContextCancellation(t *testing.T) {
	items := makeTestItems(250)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	calls := 0
	summary := RunChunks(ctx, items, RunOptions{}, func(_ context.Context, chunk []map[string]any) (int, []Failure, error) {
		calls++
		if calls == 1 {
			cancel()
		}
		return len(chunk), nil, nil
	})

	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (should stop after cancellation)", calls)
	}
	if summary.Total != 250 || summary.Succeeded != 100 || len(summary.Failed) != 0 {
		t.Fatalf("unexpected summary: %#v", summary)
	}
}
