package toolhandler

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
)

// CodeSearchChunk is one embedded source fragment. The host owns file
// discovery, chunking, embedding, and persistence. The handler receives only
// the searchable values and vectors.
type CodeSearchChunk struct {
	Path      string
	StartLine int
	Text      string
	Vector    []float32
}

// CodeSearchIndex is the current incremental index snapshot.
type CodeSearchIndex struct {
	Chunks []CodeSearchChunk
}

// CodeSearchOperations are the host-owned indexing and embedding effects.
type CodeSearchOperations interface {
	LoadIndex(ctx context.Context) (CodeSearchIndex, error)
	EmbedQuery(ctx context.Context, query string) ([]float32, error)
}

// CodeSearchHandler coordinates semantic code search. It owns query
// validation, similarity ranking, and result formatting, but has no file,
// network, runtime, session, or presentation state.
type CodeSearchHandler struct {
	ops CodeSearchOperations
}

// NewCodeSearchHandler returns a stateless semantic-search coordinator.
func NewCodeSearchHandler(ops CodeSearchOperations) CodeSearchHandler {
	return CodeSearchHandler{ops: ops}
}

// CodeSearch finds source chunks whose embeddings are nearest to the query.
func (h CodeSearchHandler) CodeSearch(a Args) string {
	query := strings.TrimSpace(a.Str("query"))
	if query == "" {
		return "ERROR: query must not be empty"
	}
	ctx := a.Context()
	idx, err := h.ops.LoadIndex(ctx)
	if err != nil {
		return "ERROR: semantic index unavailable: " + err.Error() + " — fall back to search_files."
	}
	if len(idx.Chunks) == 0 {
		return "(no indexable source files in this workdir)"
	}
	queryVector, err := h.ops.EmbedQuery(ctx, query)
	if err != nil {
		return "ERROR: " + err.Error() + " — fall back to search_files."
	}

	type hit struct {
		chunk CodeSearchChunk
		score float64
	}
	hits := make([]hit, 0, len(idx.Chunks))
	for _, chunk := range idx.Chunks {
		if len(chunk.Vector) > 0 {
			hits = append(hits, hit{chunk: chunk, score: cosine(queryVector, chunk.Vector)})
		}
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	if len(hits) > 6 {
		hits = hits[:6]
	}

	var b strings.Builder
	for _, hit := range hits {
		snippet := hit.chunk.Text
		if len(snippet) > 300 {
			snippet = snippet[:300] + "…"
		}
		fmt.Fprintf(&b, "%s:%d (%.2f)\n%s\n\n", hit.chunk.Path, hit.chunk.StartLine, hit.score, snippet)
	}
	return b.String()
}

// cosine returns the cosine similarity of two equal-length vectors.
func cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
