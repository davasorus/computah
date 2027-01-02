package toolsext

import (
	"context"
	"os/exec"
	"strings"
	"time"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/toolhandler"
)

// sandboxDiagnosticsOperations keeps toolchain discovery, subprocess
// execution, cancellation, and path resolution in the host. The handler owns
// result shaping and output parsing.
type sandboxDiagnosticsOperations struct {
	sandbox *agent.Sandbox
}

func (o sandboxDiagnosticsOperations) Available(context.Context) toolhandler.DiagnosticsBackend {
	if goplsAvailable() {
		return toolhandler.DiagnosticsGopls
	}
	return toolhandler.DiagnosticsGoVet
}

func (o sandboxDiagnosticsOperations) Run(ctx context.Context, backend toolhandler.DiagnosticsBackend, req toolhandler.DiagnosticsRequest) toolhandler.DiagnosticsResult {
	switch backend {
	case toolhandler.DiagnosticsGopls:
		cmdCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cmdCtx, "gopls", "check", req.Target)
		cmd.Dir = o.sandbox.Root
		out, _ := cmd.CombinedOutput() // nonzero exit is normal when diagnostics exist
		return toolhandler.DiagnosticsResult{Output: string(out)}
	case toolhandler.DiagnosticsGoVet:
		cmdCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cmdCtx, "go", "vet", req.Pattern)
		cmd.Dir = o.sandbox.Root
		out, err := cmd.CombinedOutput() // nonzero exit is normal when problems exist
		return toolhandler.DiagnosticsResult{
			Output:   string(out),
			Err:      err,
			TimedOut: cmdCtx.Err() == context.DeadlineExceeded,
			Canceled: cmdCtx.Err() != nil && cmdCtx.Err() != context.DeadlineExceeded,
		}
	default:
		return toolhandler.DiagnosticsResult{}
	}
}

func toolGoDiagnostics(s *agent.Sandbox, a agent.ToolArgs) string {
	target := strings.TrimSpace(a.Str("path"))
	abs := s.Root
	if target != "" {
		if resolved, err := s.Resolve(target); err == nil {
			abs = resolved
		}
	}
	req := toolhandler.DiagnosticsRequest{
		Root:    s.Root,
		Target:  abs,
		Pattern: toolhandler.VetPackagePattern(s.Root, abs),
	}
	h := toolhandler.NewDiagnosticsHandler(sandboxDiagnosticsOperations{sandbox: s})
	return h.GoDiagnostics(a.Context(), req)
}

// parseGoVet keeps the existing helper available to package tests while the
// stateless parser lives in toolhandler.
func parseGoVet(out, root string) []string {
	return toolhandler.ParseGoVet(out, root)
}
