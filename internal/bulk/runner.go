package bulk

import "context"

// DefaultChunkSize is the default number of items processed per chunk.
const DefaultChunkSize = 100

// Failure describes a single failed item in a bulk run.
type Failure struct {
	Index int            `json:"index"`
	Item  map[string]any `json:"item,omitempty"`
	Error string         `json:"error"`
}

// Summary aggregates the outcome of a chunked bulk run.
type Summary struct {
	Total     int       `json:"total"`
	Succeeded int       `json:"succeeded"`
	Failed    []Failure `json:"failed"`
}

// RunOptions configures RunChunks behavior.
type RunOptions struct {
	ChunkSize  int // default DefaultChunkSize (100)
	FailFast   bool
	OnProgress func(processed, total int)
}

// RunChunks splits items into chunks of opts.ChunkSize (defaulting to DefaultChunkSize)
// and invokes fn sequentially for each chunk, aggregating results into a Summary.
func RunChunks(
	ctx context.Context,
	items []map[string]any,
	opts RunOptions,
	fn func(ctx context.Context, chunk []map[string]any) (succeeded int, failures []Failure, err error),
) Summary {
	chunkSize := opts.ChunkSize
	if chunkSize <= 0 {
		chunkSize = DefaultChunkSize
	}

	summary := Summary{
		Total:  len(items),
		Failed: make([]Failure, 0),
	}

	for start := 0; start < len(items); start += chunkSize {
		if ctx.Err() != nil {
			break
		}

		end := start + chunkSize
		if end > len(items) {
			end = len(items)
		}
		chunk := items[start:end]

		succeeded, failures, err := fn(ctx, chunk)
		if err != nil {
			for i, item := range chunk {
				summary.Failed = append(summary.Failed, Failure{
					Index: start + i,
					Item:  item,
					Error: err.Error(),
				})
			}
			if opts.OnProgress != nil {
				opts.OnProgress(end, len(items))
			}
			if opts.FailFast {
				break
			}
			continue
		}

		summary.Succeeded += succeeded
		for _, f := range failures {
			if f.Index >= 0 && f.Index < len(chunk) {
				f.Index = start + f.Index
			}
			summary.Failed = append(summary.Failed, f)
		}

		if opts.OnProgress != nil {
			opts.OnProgress(end, len(items))
		}
		if len(failures) > 0 && opts.FailFast {
			break
		}
	}

	return summary
}
