package toolhandler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type codeSearchArgs struct {
	query string
	ctx   context.Context
}

func (a codeSearchArgs) Str(key string) string {
	if key == "query" {
		return a.query
	}
	return ""
}

func (codeSearchArgs) Num(string) int   { return 0 }
func (codeSearchArgs) Bool(string) bool { return false }
func (a codeSearchArgs) Context() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}

type fakeCodeSearchOperations struct {
	index      CodeSearchIndex
	indexErr   error
	queryVec   []float32
	queryErr   error
	calls      []string
	ctx        context.Context
	embedQuery string
}

func (f *fakeCodeSearchOperations) LoadIndex(ctx context.Context) (CodeSearchIndex, error) {
	f.calls = append(f.calls, "index")
	f.ctx = ctx
	return f.index, f.indexErr
}

func (f *fakeCodeSearchOperations) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	f.calls = append(f.calls, "embed")
	f.ctx = ctx
	f.embedQuery = query
	return f.queryVec, f.queryErr
}

func TestCodeSearchRejectsEmptyQueryBeforeEffects(t *testing.T) {
	ops := &fakeCodeSearchOperations{}
	h := NewCodeSearchHandler(ops)
	if got := h.CodeSearch(codeSearchArgs{query: "   "}); got != "ERROR: query must not be empty" {
		t.Fatalf("result = %q", got)
	}
	if len(ops.calls) != 0 {
		t.Fatalf("calls = %v", ops.calls)
	}
}

func TestCodeSearchIndexFailure(t *testing.T) {
	ops := &fakeCodeSearchOperations{indexErr: errors.New("index unavailable")}
	h := NewCodeSearchHandler(ops)
	got := h.CodeSearch(codeSearchArgs{query: "retry connections"})
	want := "ERROR: semantic index unavailable: index unavailable — fall back to search_files."
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	if strings.Join(ops.calls, "|") != "index" {
		t.Fatalf("calls = %v", ops.calls)
	}
}

func TestCodeSearchEmptyIndex(t *testing.T) {
	ops := &fakeCodeSearchOperations{}
	h := NewCodeSearchHandler(ops)
	got := h.CodeSearch(codeSearchArgs{query: "retry connections"})
	if got != "(no indexable source files in this workdir)" {
		t.Fatalf("result = %q", got)
	}
	if strings.Join(ops.calls, "|") != "index" {
		t.Fatalf("calls = %v", ops.calls)
	}
}

func TestCodeSearchQueryEmbeddingFailure(t *testing.T) {
	ops := &fakeCodeSearchOperations{
		index:    CodeSearchIndex{Chunks: []CodeSearchChunk{{Path: "a.go", Vector: []float32{1}}}},
		queryErr: errors.New("embed offline"),
	}
	h := NewCodeSearchHandler(ops)
	got := h.CodeSearch(codeSearchArgs{query: "  retry connections  "})
	want := "ERROR: embed offline — fall back to search_files."
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	if ops.embedQuery != "retry connections" {
		t.Fatalf("query = %q", ops.embedQuery)
	}
	if strings.Join(ops.calls, "|") != "index|embed" {
		t.Fatalf("calls = %v", ops.calls)
	}
}

func TestCodeSearchRanksFormatsAndLimits(t *testing.T) {
	ops := &fakeCodeSearchOperations{
		queryVec: []float32{1, 0},
		index: CodeSearchIndex{Chunks: []CodeSearchChunk{
			{Path: "exact.go", StartLine: 10, Text: "exact match", Vector: []float32{1, 0}},
			{Path: "partial.go", StartLine: 20, Text: "partial match", Vector: []float32{0.5, 0.5}},
			{Path: "skip.go", StartLine: 30, Text: "no vector"},
		}},
	}
	h := NewCodeSearchHandler(ops)
	ctx := context.WithValue(context.Background(), struct{}{}, "turn")
	got := h.CodeSearch(codeSearchArgs{query: "find it", ctx: ctx})

	if ops.ctx != ctx {
		t.Fatal("turn context was not propagated")
	}
	if !strings.HasPrefix(got, "exact.go:10 (1.00)\nexact match\n\n") {
		t.Fatalf("first hit = %q", got)
	}
	if !strings.Contains(got, "partial.go:20 (0.71)\npartial match\n\n") {
		t.Fatalf("result = %q", got)
	}
	if strings.Contains(got, "skip.go") {
		t.Fatalf("zero-vector chunk must be skipped: %q", got)
	}
	if strings.Index(got, "exact.go") > strings.Index(got, "partial.go") {
		t.Fatalf("hits are not ranked by similarity: %q", got)
	}
}

func TestCodeSearchLimitsToSixHits(t *testing.T) {
	chunks := make([]CodeSearchChunk, 0, 8)
	for i := 0; i < 8; i++ {
		chunks = append(chunks, CodeSearchChunk{
			Path:      fmt.Sprintf("f%d.go", i),
			StartLine: i + 1,
			Text:      "chunk",
			Vector:    []float32{1, float32(i)},
		})
	}
	ops := &fakeCodeSearchOperations{
		queryVec: []float32{1, 0},
		index:    CodeSearchIndex{Chunks: chunks},
	}
	h := NewCodeSearchHandler(ops)
	got := h.CodeSearch(codeSearchArgs{query: "query"})
	if strings.Count(got, ".go:") != 6 {
		t.Fatalf("hit count = %d, want 6\n%s", strings.Count(got, ".go:"), got)
	}
	if strings.Contains(got, "f7.go") {
		t.Fatalf("least similar hit must be truncated: %q", got)
	}
}

func TestCodeSearchTruncatesSnippets(t *testing.T) {
	ops := &fakeCodeSearchOperations{
		queryVec: []float32{1},
		index: CodeSearchIndex{Chunks: []CodeSearchChunk{{
			Path:      "long.go",
			StartLine: 1,
			Text:      strings.Repeat("x", 301),
			Vector:    []float32{1},
		}}},
	}
	h := NewCodeSearchHandler(ops)
	got := h.CodeSearch(codeSearchArgs{query: "query"})
	if !strings.HasSuffix(got, strings.Repeat("x", 300)+"…\n\n") {
		t.Fatalf("snippet was not truncated at 300 bytes: %q", got[len(got)-20:])
	}
}

func TestCosine(t *testing.T) {
	tests := []struct {
		name string
		a    []float32
		b    []float32
		want float64
	}{
		{name: "identical", a: []float32{1, 0}, b: []float32{1, 0}, want: 1},
		{name: "orthogonal", a: []float32{1, 0}, b: []float32{0, 1}, want: 0},
		{name: "length mismatch", a: []float32{1}, b: []float32{1, 2}, want: 0},
		{name: "empty", want: 0},
		{name: "zero vector", a: []float32{0, 0}, b: []float32{1, 1}, want: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := cosine(test.a, test.b); got != test.want {
				t.Fatalf("cosine() = %v, want %v", got, test.want)
			}
		})
	}
}
