package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/davasorus/computah/internal/core"
	"github.com/davasorus/computah/internal/toolhandler"
)

// sandboxEditOperations keeps session state, mutation, and hook effects in the
// agent. toolhandler only coordinates request and result flow.
type sandboxEditOperations struct {
	sandbox *Sandbox
}

func (o sandboxEditOperations) WriteFile(ctx context.Context, req toolhandler.WriteRequest) (*toolhandler.WriteResult, *toolhandler.Rejection) {
	s := o.sandbox
	rel := req.Path
	if isProtected(rel) {
		return nil, &toolhandler.Rejection{
			Message: "ERROR: " + core.LogSafe(rel) + " matches a protected pattern (key material / user-configured). The agent may not write it; ask the user to change it themselves if needed.",
			Kind:    toolhandler.RejectWriteProtected,
		}
	}
	if strings.HasSuffix(rel, "/") || strings.HasSuffix(rel, "\\") {
		return nil, &toolhandler.Rejection{
			Message: "ERROR: path is a directory. Directories are created automatically when you write a file inside them; write a file instead.",
			Kind:    toolhandler.RejectWriteDirectory,
		}
	}
	trimmed := strings.TrimSpace(req.Content)
	if trimmed == "" || (strings.HasPrefix(trimmed, "<") && strings.HasSuffix(trimmed, ">") && !strings.Contains(trimmed, "\n")) {
		return nil, &toolhandler.Rejection{
			Message: "ERROR: empty or placeholder content rejected. Write the file's FULL, final content.",
			Kind:    toolhandler.RejectWritePlaceholder,
		}
	}
	path, err := s.resolve(rel)
	if err != nil {
		return nil, &toolhandler.Rejection{Message: "ERROR: " + err.Error(), Kind: toolhandler.RejectWritePath, Detail: err.Error()}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, &toolhandler.Rejection{Message: "ERROR: " + err.Error(), Kind: toolhandler.RejectWriteSilent}
	}
	prevData, _ := os.ReadFile(path)
	overwrote, err := s.backup(path)
	if err != nil {
		return nil, &toolhandler.Rejection{Message: "ERROR: " + err.Error(), Kind: toolhandler.RejectWriteSilent}
	}
	content := req.Content
	if err := s.ApplyMutations([]SandboxMutation{{Path: path, Data: []byte(content)}}); err != nil {
		return nil, &toolhandler.Rejection{Message: "ERROR: " + err.Error(), Kind: toolhandler.RejectWriteSilent}
	}
	result := &toolhandler.WriteResult{
		Path:      rel,
		FullPath:  path,
		Bytes:     len(content),
		Overwrote: overwrote,
		Previous:  string(prevData),
		Content:   content,
	}
	if overwrote {
		result.Backup = s.backupDestination(path)
	}
	return result, nil
}

func (o sandboxEditOperations) EditFile(ctx context.Context, req toolhandler.EditRequest) (*toolhandler.EditResult, *toolhandler.Rejection) {
	s := o.sandbox
	if isProtected(req.Path) {
		return nil, &toolhandler.Rejection{
			Message: "ERROR: " + core.LogSafe(req.Path) + " matches a protected pattern (key material / user-configured). The agent may not modify it; ask the user to change it themselves if needed.",
			Kind:    toolhandler.RejectEditProtected,
		}
	}
	if req.OldText == "" {
		return nil, &toolhandler.Rejection{
			Message: "ERROR: old_str must not be empty. To create a new file, use write_file.",
			Kind:    toolhandler.RejectGeneric,
		}
	}
	path, err := s.resolve(req.Path)
	if err != nil {
		return nil, &toolhandler.Rejection{Message: "ERROR: " + err.Error(), Kind: toolhandler.RejectGeneric}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, &toolhandler.Rejection{Message: "ERROR: " + err.Error(), Kind: toolhandler.RejectGeneric}
	}
	content := string(data)
	oldStr := req.OldText
	n := strings.Count(content, oldStr)
	usedFuzzy := false
	if n == 0 {
		if fuzzyOld, ok := fuzzyFind(content, oldStr); ok {
			oldStr = fuzzyOld
			n = strings.Count(content, oldStr)
			usedFuzzy = true
		}
	}
	switch {
	case n == 0:
		message := "ERROR: old_str not found in file. " + closestLines(content, oldStr) +
			"\nMatch the file's exact bytes (copy from the lines above), or rewrite the whole file with write_file."
		return nil, &toolhandler.Rejection{Message: message, Kind: toolhandler.RejectEditNotFound}
	case n > 1 && !req.ReplaceAll:
		message := fmt.Sprintf("ERROR: old_str appears %d times; it must be unique. Include more surrounding context to disambiguate, or set replace_all=true to replace all %d occurrences.", n, n)
		return nil, &toolhandler.Rejection{Message: message, Kind: toolhandler.RejectEditAmbiguous, Count: n}
	}
	if _, err := s.backup(path); err != nil {
		return nil, &toolhandler.Rejection{Message: "ERROR: " + err.Error(), Kind: toolhandler.RejectGeneric}
	}
	count := 1
	if req.ReplaceAll {
		count = n
	}
	updated := strings.Replace(content, oldStr, req.NewText, count)
	if err := s.ApplyMutations([]SandboxMutation{{Path: path, Data: []byte(updated)}}); err != nil {
		return nil, &toolhandler.Rejection{Message: "ERROR: " + err.Error(), Kind: toolhandler.RejectGeneric}
	}
	return &toolhandler.EditResult{
		Path:         req.Path,
		FullPath:     path,
		Previous:     content,
		Content:      updated,
		Replacements: count,
		FuzzyMatch:   usedFuzzy,
		Backup:       s.backupDestination(path),
	}, nil
}

func (o sandboxEditOperations) RunPostEditHook(ctx context.Context, path string) (string, bool) {
	return runHookContextForRuntime(ctx, RuntimeFromContext(ctx), "post_edit", map[string]string{"file": path})
}

// sandboxEditPresenter reproduces the terminal/TUI output from semantic
// results. Structured diff emission remains in the agent.
type sandboxEditPresenter struct{}

func (sandboxEditPresenter) WriteSucceeded(result toolhandler.WriteResult) {
	if result.Overwrote {
		emitLineC(cYellow, fmt.Sprintf("  ✏ OVERWROTE %s (%d bytes, backup at %s)", result.FullPath, result.Bytes, result.Backup))
	} else {
		emitLineC(cGreen, fmt.Sprintf("  ✏ created %s (%d bytes)", result.FullPath, result.Bytes))
	}
	if result.Overwrote {
		hunks := diffLines(result.Previous, result.Content)
		emitDiffPair(hunks, useColor, 24)
	}
}

func (sandboxEditPresenter) EditSucceeded(result toolhandler.EditResult) {
	fuzzyNote := ""
	if result.FuzzyMatch {
		fuzzyNote = " [whitespace-normalized match]"
	}
	emitLineC(cYellow, fmt.Sprintf("  ✏ EDITED %s (%d replacement(s), backup at %s)%s", result.FullPath, result.Replacements, result.Backup, fuzzyNote))
	hunks := diffLines(result.Previous, result.Content)
	emitDiffPair(hunks, useColor, 24)
}

func (sandboxEditPresenter) WriteRejected(req toolhandler.WriteRequest, rejection *toolhandler.Rejection) {
	switch rejection.Kind {
	case toolhandler.RejectWriteProtected:
		emitLineC(cRed, "  ✗ REJECTED write to "+core.LogSafe(req.Path)+" (protected path)")
	case toolhandler.RejectWriteDirectory:
		emitLineC(cRed, fmt.Sprintf("  ✗ REJECTED write to %s (directory path)", core.LogSafe(req.Path)))
	case toolhandler.RejectWritePlaceholder:
		emitLineC(cRed, fmt.Sprintf("  ✗ REJECTED write to %s (empty/placeholder content)", core.LogSafe(req.Path)))
	case toolhandler.RejectWritePath:
		emitLineC(cRed, fmt.Sprintf("  ✗ REJECTED write to %s (%s)", core.LogSafe(req.Path), rejection.Detail))
	}
}

func (sandboxEditPresenter) EditRejected(req toolhandler.EditRequest, rejection *toolhandler.Rejection) {
	switch rejection.Kind {
	case toolhandler.RejectEditProtected:
		emitLineC(cRed, "  ✗ REJECTED edit of "+core.LogSafe(req.Path)+" (protected path)")
	case toolhandler.RejectEditNotFound:
		emitLineC(cRed, fmt.Sprintf("  ✗ REJECTED edit of %s (old_str not found)", req.Path))
	case toolhandler.RejectEditAmbiguous:
		emitLineC(cRed, fmt.Sprintf("  ✗ REJECTED edit of %s (old_str appears %d times)", req.Path, rejection.Count))
	}
}

func (s *Sandbox) editToolHandler() toolhandler.EditHandler {
	return toolhandler.NewEditHandler(sandboxEditOperations{sandbox: s}, sandboxEditPresenter{})
}
