// PR12 acceptance: two sessions run in one process under -race.
//
// The test uses an in-process HTTP stub so each controller executes a real
// turn. The sessions share a Runtime (process scope) but must not share
// conversation state: todos, stats, checkpoint history, model selection, or
// the approval broker's pending request.
package agent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTwoSessionsInOneProcessAreIsolated(t *testing.T) {
	preserveRuntime(t)
	StartRuntime()
	t.Cleanup(CancelRuntime)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello from model\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)

	rt := NewRuntime()
	rt.SetConnection(srv.URL, "shared-model")
	rt.SetModelConfig("plan-model", "fast-model", "aux-model")
	rt.SetEfforts("low", "high")
	rt.SetVerifyCommand("")
	rt.SetBudgetConfig(0, 0)
	rt.SetPricing(1, 2)

	rootA := initGitRepo(t)
	rootB := initGitRepo(t)
	stA := NewSessionStore(rootA)
	stB := NewSessionStore(rootB)
	t.Cleanup(func() { stA.Close(); stB.Close() })

	sessionA := rt.NewSession()
	sessionB := rt.NewSession()
	ctrlA := NewSessionControllerWithSession(rt, sessionA, srv.URL, "model-a", &Sandbox{Root: rootA}, stA,
		[]Message{{Role: "system", Content: "sys-a"}})
	ctrlB := NewSessionControllerWithSession(rt, sessionB, srv.URL, "model-b", &Sandbox{Root: rootB}, stB,
		[]Message{{Role: "system", Content: "sys-b"}})
	t.Cleanup(func() { ctrlA.Shutdown(); ctrlB.Shutdown() })

	if ctrlA.Model() != "model-a" || ctrlB.Model() != "model-b" {
		t.Fatalf("session model leaked: a=%q b=%q", ctrlA.Model(), ctrlB.Model())
	}

	ctrlA.Session().setTodos([]todoItem{{Text: "session A task"}})
	ctrlB.Session().setTodos([]todoItem{{Text: "session B task"}, {Text: "done", Done: true}})
	if got := ctrlA.Session().currentTodos(); len(got) != 1 || got[0].Text != "session A task" {
		t.Fatalf("session A todos = %+v", got)
	}
	if got := ctrlB.Session().currentTodos(); len(got) != 2 {
		t.Fatalf("session B todos = %+v", got)
	}

	ctrlA.Checkpoint("turn A")
	ctrlB.Checkpoint("turn B")
	ctrlB.Checkpoint("turn B2")
	if got := len(ctrlA.Checkpoints()); got != 1 {
		t.Fatalf("session A checkpoints = %d, want 1", got)
	}
	if got := len(ctrlB.Checkpoints()); got != 2 {
		t.Fatalf("session B checkpoints = %d, want 2", got)
	}
	ctrlA.ClearCheckpoints()
	if got := len(ctrlA.Checkpoints()); got != 0 {
		t.Fatalf("session A checkpoints after clear = %d", got)
	}
	if got := len(ctrlB.Checkpoints()); got != 2 {
		t.Fatalf("session B checkpoints changed by A clear = %d", got)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	var resA, resB TurnResult
	go func() { defer wg.Done(); resA = ctrlA.RunPrompt("hello A") }()
	go func() { defer wg.Done(); resB = ctrlB.RunPrompt("hello B") }()
	wg.Wait()

	if resA.Err != nil || resB.Err != nil {
		t.Fatalf("turns failed: a=%v b=%v", resA.Err, resB.Err)
	}
	if got := finalAssistantAnswer(resA.Messages); got != "hello from model" {
		t.Fatalf("A answer = %q", got)
	}
	if got := finalAssistantAnswer(resB.Messages); got != "hello from model" {
		t.Fatalf("B answer = %q", got)
	}
	if len(resA.Messages) != 3 || len(resB.Messages) != 3 {
		t.Fatalf("unexpected transcript length: A=%d B=%d", len(resA.Messages), len(resB.Messages))
	}
	if resA.Messages[0].Content != "sys-a" || resB.Messages[0].Content != "sys-b" {
		t.Fatalf("system prompts crossed: A=%q B=%q", resA.Messages[0].Content, resB.Messages[0].Content)
	}
	if resA.Messages[1].Content != "hello A" || resB.Messages[1].Content != "hello B" {
		t.Fatalf("user prompts crossed: A=%q B=%q", resA.Messages[1].Content, resB.Messages[1].Content)
	}
	if &resA.Messages[0] == &resB.Messages[0] {
		t.Fatal("transcript backing arrays are shared")
	}

	statsA := StatsForSession(ctrlA.Session())
	statsB := StatsForSession(ctrlB.Session())
	if statsA.Requests != 1 || statsB.Requests != 1 {
		t.Fatalf("stats leaked: A=%d B=%d", statsA.Requests, statsB.Requests)
	}
	if statsA.GenTk == 0 || statsB.GenTk == 0 {
		t.Fatalf("stats did not record per session: A=%+v B=%+v", statsA, statsB)
	}

	// A second turn in one session must leave the other session's stats alone.
	beforeB := StatsForSession(ctrlB.Session()).Requests
	if res := ctrlA.RunPrompt("again A"); res.Err != nil {
		t.Fatalf("second A turn: %v", res.Err)
	}
	if got := StatsForSession(ctrlA.Session()).Requests; got != 2 {
		t.Fatalf("A requests = %d, want 2", got)
	}
	if got := StatsForSession(ctrlB.Session()).Requests; got != beforeB {
		t.Fatalf("B stats changed after A turn: %d -> %d", beforeB, got)
	}
}

func TestRuntimeIsolationForRegistryAndApprovals(t *testing.T) {
	preserveRuntime(t)
	rtA := NewRuntime()
	rtB := NewRuntime()

	rtA.ToolRegistry().register(Tool{Name: "tool_a", Desc: "A"})
	rtB.ToolRegistry().register(Tool{Name: "tool_b", Desc: "B"})

	if _, ok := rtA.ToolRegistry().lookup("tool_b"); ok {
		t.Fatal("runtime A saw runtime B's tool")
	}
	if _, ok := rtB.ToolRegistry().lookup("tool_a"); ok {
		t.Fatal("runtime B saw runtime A's tool")
	}
	if _, ok := rtA.ToolRegistry().lookup("tool_a"); !ok {
		t.Fatal("runtime A lost its tool")
	}
	if _, ok := rtB.ToolRegistry().lookup("tool_b"); !ok {
		t.Fatal("runtime B lost its tool")
	}

	rtA.Approvals().setMode(approvalWeb)
	if rtB.Approvals().modeForRequest() != approvalTerminal {
		t.Fatal("runtime B inherited runtime A's approval mode")
	}

	rtA.SetConnection("http://a", "model-a")
	rtB.SetConnection("http://b", "model-b")
	if rtA.BaseURL() != "http://a" || rtB.BaseURL() != "http://b" {
		t.Fatalf("runtime config leaked: A=%q B=%q", rtA.BaseURL(), rtB.BaseURL())
	}
	if rtA.Model() != "model-a" || rtB.Model() != "model-b" {
		t.Fatalf("runtime model leaked: A=%q B=%q", rtA.Model(), rtB.Model())
	}

	// The legacy runtime remains the compatibility default and must not be
	// affected by isolated runtimes.
	if DefaultRuntime() == rtA || DefaultRuntime() == rtB {
		t.Fatal("NewRuntime returned the default runtime")
	}
}

func TestLegacyRuntimeStillSeesCompatibilityGlobals(t *testing.T) {
	oldModel := runtimeModel()
	setRuntimeModel("legacy-model")
	t.Cleanup(func() { setRuntimeModel(oldModel) })

	rt := DefaultRuntime()
	if rt.Model() != "legacy-model" {
		t.Fatalf("legacy model = %q", rt.Model())
	}
	rt.SetModel("legacy-updated")
	if runtimeModel() != "legacy-updated" {
		t.Fatalf("runtimeModel() = %q", runtimeModel())
	}
	setRuntimeModel(oldModel)
}

func TestSessionBudgetIsolated(t *testing.T) {
	preserveRuntime(t)
	rt := NewRuntime()
	rt.SetBudgetConfig(0, 1)
	now := time.Now()
	a := rt.NewSession()
	a.start = now.Add(-time.Hour)
	b := rt.NewSession()
	b.start = now.Add(-time.Hour)
	a.stats.genTk = 5000
	b.stats.genTk = 100

	outA := a.renderBudget()
	outB := b.renderBudget()
	if !strings.Contains(outA, "5k") || !strings.Contains(outB, "0k") {
		t.Fatalf("budget leaked:\nA=%s\nB=%s", outA, outB)
	}
}
