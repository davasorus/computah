// Semantic git tools — structured, read-only access to repository history so
// the model can understand code provenance without shelling out through
// run_command and parsing raw `git` text itself.
//
// Three tools:
//
//	git_log   — recent commits (hash, author, date, subject), optionally for a path
//	git_blame — who last changed each line of a file (or a line range)
//	git_show  — a single commit's message + diff
//
// All are read-only (no working-tree mutation), so they're marked read-only:
// available in plan mode and safe to batch. They use `git --no-pager` with
// stable formatting and confine any path argument to the workspace via the
// sandbox, matching the file tools' safety model.
package toolsext

import (
	"context"
	"strings"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
	"github.com/davasorus/computah/internal/gitx"
)

// The agent injects its hardened Git read implementation. The tools package
// owns argument validation, path confinement, and result formatting.
var gitReader = gitx.Reader{
	Read: func(ctx context.Context, root string, args ...string) (string, int, error) {
		return agent.ExecGitReadContext(ctx, root, args...)
	},
}

// Compatibility helpers keep the existing package tests and callers on the
// extracted formatter without owning a second implementation.
const (
	gitFieldSep  = "\x1f"
	gitRecordSep = "\x1e"
)

func formatGitLog(raw string) string              { return gitx.FormatLog(raw) }
func formatGitShow(out string, budget int) string { return gitx.FormatShow(out, budget) }
func cutUTF8(s string, limit int) string          { return gitx.CutUTF8(s, limit) }

func toolGitLog(s *agent.Sandbox, a agent.ToolArgs) string {
	path := ""
	if p := strings.TrimSpace(a.Str("path")); p != "" {
		abs, err := core.ConfinePath(s.Root, p)
		if err != nil {
			return "ERROR: " + err.Error()
		}
		path = abs
	}
	out, code, err := gitReader.Log(a.Context(), s.Root, path, a.Num("count"))
	return gitx.LogResult(out, code, err)
}

func toolGitBlame(s *agent.Sandbox, a agent.ToolArgs) string {
	file := strings.TrimSpace(a.Str("file"))
	if file == "" {
		return "ERROR: file is required"
	}
	abs, err := core.ConfinePath(s.Root, file)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	out, code, err := gitReader.Blame(a.Context(), s.Root, abs, a.Num("start_line"), a.Num("end_line"))
	return gitx.BlameResult(file, out, code, err)
}

func toolGitShow(s *agent.Sandbox, a agent.ToolArgs) string {
	ref := strings.TrimSpace(a.Str("ref"))
	if ref == "" {
		ref = "HEAD"
	}
	// Guard against a ref that's actually flags/options (defense against the
	// model passing something that starts with '-'); a legitimate ref never
	// begins with a dash.
	if strings.HasPrefix(ref, "-") {
		return "ERROR: invalid ref (must not start with '-')"
	}
	out, code, err := gitReader.Show(a.Context(), s.Root, ref)
	return gitx.ShowResult(ref, out, code, err)
}

// RegisterGitTools adds the read-only semantic git tools to the engine.
func RegisterGitTools() {
	agent.RegisterTools(
		agent.Tool{
			Name: "git_log",
			Desc: "Show recent commit history as a structured list (hash, date, author, subject). Use to understand how code evolved or find when something changed. Optionally scope to a file or directory path, and set count (default 15, max 100).",
			Props: map[string]any{
				"count": map[string]any{"type": "integer", "description": "How many commits to show (default 15, max 100)"},
				"path":  map[string]any{"type": "string", "description": "Optional file or directory to scope history to"},
			},
			Handler: toolGitLog,
		},
		agent.Tool{
			Name: "git_blame",
			Desc: "Show who last changed each line of a file, with commit and date — use to find the origin of a specific line or block before editing it. Optionally scope to a line range with start_line/end_line.",
			Props: map[string]any{
				"file":       map[string]any{"type": "string", "description": "Path to the file to blame"},
				"start_line": map[string]any{"type": "integer", "description": "First line of an optional range"},
				"end_line":   map[string]any{"type": "integer", "description": "Last line of an optional range"},
			},
			Required: []string{"file"},
			Handler:  toolGitBlame,
		},
		agent.Tool{
			Name: "git_show",
			Desc: "Show a single commit's summary and diff (message, changed-file stats, and patch). Use to inspect exactly what a commit changed. ref defaults to HEAD; accepts any commit-ish (hash, tag, HEAD~2).",
			Props: map[string]any{
				"ref": map[string]any{"type": "string", "description": "Commit-ish to show (default HEAD)"},
			},
			Handler: toolGitShow,
		},
	)
	// All three are read-only: no working-tree mutation, safe in plan mode and
	// safe to batch concurrently.
	agent.MarkReadOnly("git_log")
	agent.MarkReadOnly("git_blame")
	agent.MarkReadOnly("git_show")
	agent.RebuildToolSchemas()
}
