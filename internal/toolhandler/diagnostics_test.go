package toolhandler

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type fakeDiagnosticsOperations struct {
	backend     DiagnosticsBackend
	result      DiagnosticsResult
	calls       []string
	backendSeen DiagnosticsBackend
	request     DiagnosticsRequest
	ctx         context.Context
}

func (f *fakeDiagnosticsOperations) Available(ctx context.Context) DiagnosticsBackend {
	f.calls = append(f.calls, "available")
	f.ctx = ctx
	return f.backend
}

func (f *fakeDiagnosticsOperations) Run(_ context.Context, backend DiagnosticsBackend, req DiagnosticsRequest) DiagnosticsResult {
	f.calls = append(f.calls, "run")
	f.backendSeen = backend
	f.request = req
	return f.result
}

func TestDiagnosticsHandlerGoplsOutput(t *testing.T) {
	ops := &fakeDiagnosticsOperations{
		backend: DiagnosticsGopls,
		result:  DiagnosticsResult{Output: "  internal/a.go:1:2: bad thing\n"},
	}
	h := NewDiagnosticsHandler(ops)
	req := DiagnosticsRequest{Root: "/work", Target: "/work/internal", Pattern: "./internal/..."}

	got := h.GoDiagnostics(context.Background(), req)
	want := "Diagnostics from gopls (type errors and vet findings, no build run):\ninternal/a.go:1:2: bad thing"
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	if ops.backendSeen != DiagnosticsGopls {
		t.Fatalf("backend = %v, want gopls", ops.backendSeen)
	}
	if !reflect.DeepEqual(ops.request, req) {
		t.Fatalf("request = %#v, want %#v", ops.request, req)
	}
	if strings.Join(ops.calls, "|") != "available|run" {
		t.Fatalf("calls = %v", ops.calls)
	}
}

func TestDiagnosticsHandlerGoplsClean(t *testing.T) {
	ops := &fakeDiagnosticsOperations{backend: DiagnosticsGopls}
	h := NewDiagnosticsHandler(ops)
	if got := h.GoDiagnostics(context.Background(), DiagnosticsRequest{}); got != "OK: gopls reports no diagnostics." {
		t.Fatalf("result = %q", got)
	}
}

func TestDiagnosticsHandlerGoVetClean(t *testing.T) {
	ops := &fakeDiagnosticsOperations{backend: DiagnosticsGoVet}
	h := NewDiagnosticsHandler(ops)
	want := "OK: go vet reports no build errors or vet findings. (gopls not installed; install it for type-level diagnostics without a build.)"
	if got := h.GoDiagnostics(context.Background(), DiagnosticsRequest{}); got != want {
		t.Fatalf("result = %q", got)
	}
}

func TestDiagnosticsHandlerParsesGoVetOutput(t *testing.T) {
	ops := &fakeDiagnosticsOperations{
		backend: DiagnosticsGoVet,
		result: DiagnosticsResult{
			Output: strings.Join([]string{
				"# example.com/proj/internal/agent",
				"/work/internal/agent/tools.go:42:6: undefined: frobnicate",
				"/work/internal/agent/loop.go:10: missing return",
				"go: downloading something",
				"internal/web/headless.go:85:3: declared and not used: x",
			}, "\n"),
			Err: errors.New("exit status 1"),
		},
	}
	h := NewDiagnosticsHandler(ops)

	got := h.GoDiagnostics(context.Background(), DiagnosticsRequest{Root: "/work"})
	want := "Diagnostics from `go vet` (3; gopls not installed — these include build errors):\n" +
		"  internal/agent/tools.go:42:6: undefined: frobnicate\n" +
		"  internal/agent/loop.go:10: missing return\n" +
		"  internal/web/headless.go:85:3: declared and not used: x\n"
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
}

func TestDiagnosticsHandlerGoVetRawFallback(t *testing.T) {
	ops := &fakeDiagnosticsOperations{
		backend: DiagnosticsGoVet,
		result:  DiagnosticsResult{Output: "go: cannot find main module", Err: errors.New("exit status 1")},
	}
	h := NewDiagnosticsHandler(ops)
	want := "go vet output (gopls not installed):\ngo: cannot find main module"
	if got := h.GoDiagnostics(context.Background(), DiagnosticsRequest{}); got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
}

func TestDiagnosticsHandlerGoVetTimeoutAndCancel(t *testing.T) {
	tests := []struct {
		name   string
		result DiagnosticsResult
		want   string
	}{
		{
			name:   "timeout",
			result: DiagnosticsResult{Output: "partial", TimedOut: true},
			want:   "ERROR: go vet timed out after 120s — the package may be very large; narrow with a path argument.",
		},
		{
			name:   "canceled",
			result: DiagnosticsResult{Output: "partial output", Canceled: true},
			want:   "ERROR: go vet was canceled — partial output",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ops := &fakeDiagnosticsOperations{backend: DiagnosticsGoVet, result: test.result}
			h := NewDiagnosticsHandler(ops)
			if got := h.GoDiagnostics(context.Background(), DiagnosticsRequest{}); got != test.want {
				t.Fatalf("result = %q, want %q", got, test.want)
			}
		})
	}
}

func TestDiagnosticsHandlerRejectsUnknownBackend(t *testing.T) {
	ops := &fakeDiagnosticsOperations{backend: DiagnosticsBackend(99)}
	h := NewDiagnosticsHandler(ops)
	if got := h.GoDiagnostics(context.Background(), DiagnosticsRequest{}); got != "ERROR: unsupported diagnostics backend" {
		t.Fatalf("result = %q", got)
	}
}

func TestParseGoVet(t *testing.T) {
	root := "/home/user/proj"
	out := strings.Join([]string{
		"# github.com/user/proj/internal/agent",
		"/home/user/proj/internal/agent/tools.go:42:6: undefined: frobnicate",
		"/home/user/proj/internal/agent/loop.go:10: missing return",
		"go: downloading something",
		"internal/web/headless.go:85:3: declared and not used: x",
	}, "\n")

	got := ParseGoVet(out, root)
	want := []string{
		"internal/agent/tools.go:42:6: undefined: frobnicate",
		"internal/agent/loop.go:10: missing return",
		"internal/web/headless.go:85:3: declared and not used: x",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("diagnostics = %#v, want %#v", got, want)
	}
}

func TestParseGoVetEmpty(t *testing.T) {
	if got := ParseGoVet("", "/x"); len(got) != 0 {
		t.Fatalf("empty input = %v", got)
	}
	if got := ParseGoVet("# just a header\ngo: noise", "/x"); len(got) != 0 {
		t.Fatalf("noise-only input = %v", got)
	}
}

func TestVetPackagePattern(t *testing.T) {
	tests := []struct {
		root   string
		target string
		want   string
	}{
		{root: "/work", target: "/work", want: "./..."},
		{root: "/work", target: "/work/internal/agent", want: "./internal/agent/..."},
		{root: "/work", target: "/work/internal/agent/file.go", want: "./internal/agent/file.go/..."},
		{root: "/work", target: "/other", want: "./..."},
	}
	for _, test := range tests {
		if got := VetPackagePattern(test.root, test.target); got != test.want {
			t.Errorf("VetPackagePattern(%q, %q) = %q, want %q", test.root, test.target, got, test.want)
		}
	}
}
