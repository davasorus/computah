package toolhandler

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// DiagnosticsRequest is one go_diagnostics request. Root is the workspace
// root used only for display normalization. Target is the resolved absolute
// path selected by the host. Pattern is the host's Go package pattern for the
// go vet fallback.
type DiagnosticsRequest struct {
	Root    string
	Target  string
	Pattern string
}

// DiagnosticsBackend identifies the toolchain backend selected by the host.
type DiagnosticsBackend int

const (
	DiagnosticsGopls DiagnosticsBackend = iota
	DiagnosticsGoVet
)

// DiagnosticsResult is raw toolchain output and process state. The host owns
// command creation, execution, cancellation, and timeout classification.
type DiagnosticsResult struct {
	Output   string
	Err      error
	TimedOut bool
	Canceled bool
}

// DiagnosticsOperations are host-owned toolchain effects. The handler never
// starts processes, resolves paths, or reads the workspace.
type DiagnosticsOperations interface {
	Available(ctx context.Context) DiagnosticsBackend
	Run(ctx context.Context, backend DiagnosticsBackend, req DiagnosticsRequest) DiagnosticsResult
}

// DiagnosticsHandler coordinates one diagnostics request. It owns backend
// result shaping and go vet output parsing, but has no process or session state.
type DiagnosticsHandler struct {
	ops DiagnosticsOperations
}

// NewDiagnosticsHandler returns a stateless diagnostics coordinator.
func NewDiagnosticsHandler(ops DiagnosticsOperations) DiagnosticsHandler {
	return DiagnosticsHandler{ops: ops}
}

// GoDiagnostics runs the selected backend and formats its result. Target and
// Pattern are supplied by the host so path policy stays out of this package.
func (h DiagnosticsHandler) GoDiagnostics(ctx context.Context, req DiagnosticsRequest) string {
	backend := h.ops.Available(ctx)
	result := h.ops.Run(ctx, backend, req)
	res := strings.TrimSpace(result.Output)

	switch backend {
	case DiagnosticsGopls:
		if res == "" {
			return "OK: gopls reports no diagnostics."
		}
		return "Diagnostics from gopls (type errors and vet findings, no build run):\n" + tail(res, 4096)
	case DiagnosticsGoVet:
		if result.TimedOut {
			return "ERROR: go vet timed out after 120s — the package may be very large; narrow with a path argument."
		}
		if result.Canceled {
			return "ERROR: go vet was canceled — " + tail(res, 2048)
		}
		if res == "" && result.Err == nil {
			return "OK: go vet reports no build errors or vet findings. (gopls not installed; install it for type-level diagnostics without a build.)"
		}
		diags := ParseGoVet(res, req.Root)
		if len(diags) == 0 {
			// Output that did not parse as file:line diagnostics (for example a
			// module resolution error) is still useful verbatim.
			return "go vet output (gopls not installed):\n" + tail(res, 4096)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Diagnostics from `go vet` (%d; gopls not installed — these include build errors):\n", len(diags))
		for _, d := range diags {
			b.WriteString("  " + d + "\n")
		}
		return tail(b.String(), 4096)
	default:
		return "ERROR: unsupported diagnostics backend"
	}
}

// ParseGoVet extracts file:line[:col]: message diagnostics from go vet and
// compiler output, normalizing absolute paths under root to workspace-relative
// slash paths. It drops package headers and go command noise.
func ParseGoVet(out, root string) []string {
	re := regexp.MustCompile(`^(.+?\.go):(\d+)(?::(\d+))?:\s*(.*)$`)
	var diags []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "go:") {
			continue
		}
		m := re.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		file := m[1]
		if rel, err := filepath.Rel(root, file); err == nil && !strings.HasPrefix(rel, "..") {
			file = filepath.ToSlash(rel)
		}
		loc := file + ":" + m[2]
		if m[3] != "" {
			loc += ":" + m[3]
		}
		diags = append(diags, loc+": "+m[4])
	}
	return diags
}

// VetPackagePattern returns the go vet package pattern for target relative to
// root. The host supplies both paths; this helper only shapes the pattern.
func VetPackagePattern(root, target string) string {
	if rel, err := filepath.Rel(root, target); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		return "./" + filepath.ToSlash(rel) + "/..."
	}
	return "./..."
}
