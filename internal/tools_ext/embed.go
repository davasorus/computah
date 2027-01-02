// Local semantic search over the workdir's source code (code_search).
//
// Substring search fails exactly when memory does: you remember the
// *concept* ("that clustering IP problem") but not the keyword
// (RegisterAllProvidersIP). With an embedding model loaded in LM Studio and
// "embed_model" set in config, code_search finds code by meaning.
//
// Design: source files are chunked (line-aware), embedded via the standard
// /v1/embeddings endpoint in batches, and cached in a gob file under
// ~/.agent/index/ keyed by workdir. The index is INCREMENTAL: each search
// rescans the tree by (path, mtime, size) and embeds only new or changed
// chunks — a stable tree costs one query embedding per search, nothing more.
// No vector database; at personal-project scale a linear cosine scan over a
// few thousand chunks is microseconds.
//
// Degrades gracefully: no embed_model configured → code_search is not
// registered. Embedding server errors → one dim note, no crash.
package toolsext

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
	"github.com/davasorus/computah/internal/toolhandler"
)

// embedFn is swappable for tests.
var embedFn = embedTexts

// embedTexts calls the OpenAI-compatible embeddings endpoint through the
// agent's authenticated model client, under the active turn context so Ctrl+C
// aborts indexing and query requests.
func embedTexts(ctx context.Context, texts []string) ([][]float32, error) {
	return agent.EmbedTexts(ctx, agent.CurBaseURL(), core.EmbedModel, texts)
}

// ---------- Codebase semantic search ----------
//
// search_files finds code by PATTERN; code_search finds it by MEANING:
// "where do we retry failed connections" lands on the backoff loop even
// though no line contains the word "retry". Same machinery as the note
// incremental by (path, mtime, size), gob-cached per workdir,
// batched embeddings — with code-aware chunking that remembers line
// numbers so hits are jump-to-able.

var codeExts = map[string]bool{
	".go": true, ".py": true, ".js": true, ".ts": true, ".tsx": true, ".jsx": true,
	".cs": true, ".ps1": true, ".psm1": true, ".psd1": true, ".sql": true,
	".sh": true, ".bash": true, ".yaml": true, ".yml": true, ".tf": true,
	".toml": true, ".rs": true, ".java": true, ".rb": true, ".php": true,
	".c": true, ".h": true, ".cpp": true, ".hpp": true,
}

var codeSkipDirs = map[string]bool{
	"node_modules": true, "vendor": true, "bin": true, "obj": true,
	"dist": true, "build": true, "target": true, "__pycache__": true,
}

type codeChunk struct {
	Path      string // relative to workdir
	MTime     int64
	Size      int64
	StartLine int // 1-based first line of the chunk
	Text      string
	Vec       []float32
}

type codeIndex struct {
	Model  string
	Chunks []codeChunk
}

// chunkCode splits source into ~1000-char pieces on line boundaries,
// tracking the 1-based start line of each piece.
func chunkCode(text string) []codeChunk {
	const maxChunk = 1000
	lines := strings.Split(text, "\n")
	var chunks []codeChunk
	var cur strings.Builder
	start := 1
	for i, line := range lines {
		if cur.Len() > 0 && cur.Len()+len(line) > maxChunk {
			chunks = append(chunks, codeChunk{StartLine: start, Text: cur.String()})
			cur.Reset()
			start = i + 1
		}
		if cur.Len() > 0 {
			cur.WriteByte('\n')
		}
		cur.WriteString(line)
	}
	if strings.TrimSpace(cur.String()) != "" {
		chunks = append(chunks, codeChunk{StartLine: start, Text: cur.String()})
	}
	return chunks
}

func codeFiles(root string) []string {
	var files []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") || codeSkipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !codeExts[filepath.Ext(d.Name())] || strings.HasSuffix(d.Name(), ".bak") {
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.Size() <= 256*1024 {
			files = append(files, p)
		}
		return nil
	})
	if len(files) > 2000 {
		files = files[:2000] // sanity bound for giant monorepos
	}
	return files
}

func codeIndexPath(root string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	h := sha256.Sum256([]byte(root))
	dir := filepath.Join(home, ".agent", "index")
	if os.MkdirAll(dir, 0o700) != nil {
		return ""
	}
	_ = os.Chmod(dir, 0o700)
	return filepath.Join(dir, "code-"+hex.EncodeToString(h[:8])+".gob")
}

// ensureCodeIndex builds/updates the incremental embedding index for the workdir's source files.
func ensureCodeIndex(ctx context.Context, root string) (*codeIndex, error) {
	idx := &codeIndex{Model: core.EmbedModel}
	if p := codeIndexPath(root); p != "" {
		if f, err := os.Open(p); err == nil {
			var loaded codeIndex
			if gob.NewDecoder(f).Decode(&loaded) == nil && loaded.Model == core.EmbedModel {
				idx = &loaded
			}
			_ = f.Close()
		}
	}
	byFile := map[string][]codeChunk{}
	for _, c := range idx.Chunks {
		key := fmt.Sprintf("%s|%d|%d", c.Path, c.MTime, c.Size)
		byFile[key] = append(byFile[key], c)
	}
	var fresh []codeChunk
	var pending []codeChunk
	for _, p := range codeFiles(root) {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		rel, _ := filepath.Rel(root, p)
		key := fmt.Sprintf("%s|%d|%d", rel, fi.ModTime().Unix(), fi.Size())
		if existing, ok := byFile[key]; ok {
			fresh = append(fresh, existing...)
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, c := range chunkCode(string(data)) {
			c.Path, c.MTime, c.Size = rel, fi.ModTime().Unix(), fi.Size()
			pending = append(pending, c)
		}
	}
	if len(pending) > 0 {
		_, _ = fmt.Fprintln(agent.EngineWriter(), core.Tint(core.ColorDim, fmt.Sprintf("  (indexing %d new/changed code chunk(s) for semantic search)", len(pending))))
		texts := make([]string, len(pending))
		for i, c := range pending {
			// Path context in the embedded text helps retrieval enormously.
			texts[i] = c.Path + ":\n" + c.Text
		}
		const batch = 32
		for i := 0; i < len(texts); i += batch {
			end := min(i+batch, len(texts))
			vecs, err := embedFn(ctx, texts[i:end])
			if err != nil {
				return idx, err
			}
			for j, v := range vecs {
				pending[i+j].Vec = v
			}
		}
		fresh = append(fresh, pending...)
	}
	idx.Chunks = fresh
	if p := codeIndexPath(root); p != "" {
		var buf bytes.Buffer
		if gob.NewEncoder(&buf).Encode(idx) == nil {
			_ = os.Chmod(p, 0o600)
			_ = os.WriteFile(p, buf.Bytes(), 0o600)
		}
	}
	return idx, nil
}

func toolCodeSearch(s *agent.Sandbox, a agent.ToolArgs) string {
	ops := sandboxCodeSearchOperations{sandbox: s}
	h := toolhandler.NewCodeSearchHandler(ops)
	return h.CodeSearch(a)
}

// sandboxCodeSearchOperations keeps the incremental index, embeddings client,
// and filesystem cache in the host. The handler owns query validation, ranking,
// and output formatting.
type sandboxCodeSearchOperations struct {
	sandbox *agent.Sandbox
}

func (o sandboxCodeSearchOperations) LoadIndex(ctx context.Context) (toolhandler.CodeSearchIndex, error) {
	idx, err := ensureCodeIndex(ctx, o.sandbox.Root)
	if err != nil {
		return toolhandler.CodeSearchIndex{}, err
	}
	chunks := make([]toolhandler.CodeSearchChunk, len(idx.Chunks))
	for i, chunk := range idx.Chunks {
		chunks[i] = toolhandler.CodeSearchChunk{
			Path:      chunk.Path,
			StartLine: chunk.StartLine,
			Text:      chunk.Text,
			Vector:    chunk.Vec,
		}
	}
	return toolhandler.CodeSearchIndex{Chunks: chunks}, nil
}

func (o sandboxCodeSearchOperations) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	vectors, err := embedFn(ctx, []string{query})
	if err != nil {
		return nil, err
	}
	if len(vectors) == 0 {
		return nil, fmt.Errorf("embedding service returned no query vector")
	}
	return vectors[0], nil
}

// RegisterEmbedTools adds code_search when an embedding model is configured.
func RegisterEmbedTools() {
	if core.EmbedModel == "" {
		return
	}
	agent.RegisterTools(agent.Tool{
		Name: "code_search",
		Desc: "Semantic search over this workdir's source code — finds code by MEANING, not pattern: 'where do we retry failed connections' works without the word retry appearing. Complements search_files (exact patterns/regex). Results are path:line with a snippet; read_file the hits for full context.",
		Props: map[string]any{
			"query": map[string]any{"type": "string", "description": "What the code does, in plain words"},
		},
		Required: []string{"query"},
		Handler:  toolCodeSearch,
	})
	agent.MarkReadOnly("code_search")
	agent.RebuildToolSchemas()
}
