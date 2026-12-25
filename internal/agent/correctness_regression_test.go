package agent

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSSEBoundedMalformedFrames(t *testing.T) {
	malformed := "data: {not-json}\n\n"
	if _, _, _, err := parseSSE(strings.NewReader(malformed+malformed+malformed), func(string) {}); !errors.Is(err, errStreamMalformed) {
		t.Fatalf("three malformed frames must fail, got %v", err)
	}
	// Isolated bad frames between valid ones are tolerated.
	stream := malformed +
		"data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n" +
		malformed +
		"data: [DONE]\n\n"
	msg, _, _, err := parseSSE(strings.NewReader(stream), func(string) {})
	if err != nil {
		t.Fatalf("isolated malformed frames must be tolerated: %v", err)
	}
	if msg.Content != "ok" {
		t.Fatalf("content lost around malformed frames: %q", msg.Content)
	}
}

func TestMalformedSSEIsNotRetryable(t *testing.T) {
	for _, ce := range []*ChatError{
		{Kind: ErrKindMalformed, Retryable: false},
		{Kind: ErrKindModel, Retryable: false},
	} {
		if retryable(ce) {
			t.Fatalf("kind %v must not be retryable", ce.Kind)
		}
	}
}

func TestFirstModelUsesAPIKey(t *testing.T) {
	oldKey := runtimeAPIKey()
	t.Cleanup(func() { setRuntimeAPIKey(oldKey) })
	setRuntimeAPIKey("secret")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "missing bearer", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"id":"chat-model"}]}`)
	}))
	defer srv.Close()
	got, err := firstModel(srv.URL)
	if err != nil || got != "chat-model" {
		t.Fatalf("firstModel with auth = %q, %v", got, err)
	}
}

func TestUniqueSessionBaseAvoidsCollisions(t *testing.T) {
	dir := t.TempDir()
	first := uniqueSessionBase(dir, "20261222-120000", "")
	if first != "20261222-120000" {
		t.Fatalf("first base = %q", first)
	}
	if err := os.WriteFile(filepath.Join(dir, first+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := uniqueSessionBase(dir, "20261222-120000", "")
	if second != "20261222-120000-2" {
		t.Fatalf("colliding base = %q, want -2 suffix", second)
	}
	fork := uniqueSessionBase(dir, "20261222-120000", "-fork")
	if fork != "20261222-120000-fork" {
		t.Fatalf("fork base = %q", fork)
	}
}

func TestBuiltinAutoApprovedRejectsGitWrites(t *testing.T) {
	blocked := []string{
		"git diff --output=/tmp/evil",
		"git diff --output /tmp/evil",
		"git diff --output=/tmp/evil HEAD~1",
		"git log --output=/tmp/evil",
		"git show --output=/tmp/evil HEAD",
		"git diff --ext-diff",
		"git difftool HEAD~1",
	}
	for _, cmd := range blocked {
		if builtinAutoApproved(cmd) {
			t.Errorf("must not auto-approve %q", cmd)
		}
	}
	allowed := []string{
		"git diff",
		"git diff --stat",
		"git diff HEAD~1 -- internal/agent",
		"git log --oneline -10",
		"git show HEAD",
		"git status",
	}
	for _, cmd := range allowed {
		if !builtinAutoApproved(cmd) {
			t.Errorf("must auto-approve %q", cmd)
		}
	}
}

func TestWireMessagesOmitOrigin(t *testing.T) {
	msgs := []Message{
		{Role: "system", Content: "sys", Origin: OriginSystem},
		userMessage("hello"),
		harnessUserMessage("[synthetic]"),
	}
	data, err := json.Marshal(wireMessages(msgs))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"origin"`) {
		t.Fatalf("local origin metadata leaked into model request: %s", data)
	}
	for _, want := range []string{`"role":"user"`, `"content":"hello"`, `"content":"[synthetic]"`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("wire request missing %s: %s", want, data)
		}
	}
}

func TestDistillKeepsCompactCarryOver(t *testing.T) {
	oldTodos := currentTodos()
	setTodos(nil)
	defer setTodos(oldTodos)
	summary := harnessUserMessage(promptCompactCarryOver("decided to keep X"))
	msgs := []Message{
		{Role: "system", Content: "sys"},
		summary,
		{Role: "assistant", Content: "Understood."},
		userMessage("continue"),
	}
	wire := distill(msgs, &Sandbox{Root: t.TempDir()})
	var found bool
	for _, m := range wire {
		found = found || strings.Contains(m.Content, "decided to keep X")
	}
	if !found {
		t.Fatalf("compacted summary must survive distillation: %+v", wire)
	}
}

func TestOpenSessionFileAvoidsConcurrentCollision(t *testing.T) {
	dir := t.TempDir()
	first, firstName, err := openSessionFile(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, secondName, err := openSessionFile(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if firstName == secondName {
		t.Fatalf("two sessions must not share a transcript name: %q", firstName)
	}
	if firstName == "" || secondName == "" {
		t.Fatalf("session names must not be empty: %q, %q", firstName, secondName)
	}
}
