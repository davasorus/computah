package agent

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRuntimeConfigConcurrentAccess(t *testing.T) {
	oldURL, oldModel := runtimeBaseURL(), runtimeModel()
	plan, fast, aux := runtimeModelConfig()
	oldNormal, oldPlan := runtimeEfforts()
	oldKey := runtimeAPIKey()
	oldVerify := runtimeVerifyCommand()
	oldContext := runtimeContextV2()
	t.Cleanup(func() {
		setRuntimeConnection(oldURL, oldModel)
		setRuntimeModelConfig(plan, fast, aux)
		setRuntimeEfforts(oldNormal, oldPlan)
		setRuntimeAPIKey(oldKey)
		setRuntimeVerifyCommand(oldVerify)
		setRuntimeContextV2(oldContext)
	})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			switch id % 6 {
			case 0:
				setRuntimeModel("model")
				_ = runtimeModel()
			case 1:
				setRuntimeEfforts("low", "high")
				_, _ = runtimeEfforts()
			case 2:
				setRuntimeVerifyCommand("go test ./...")
				_ = runtimeVerifyCommand()
			case 3:
				setRuntimeAPIKey("secret")
				_ = runtimeAPIKey()
			case 4:
				setRuntimeContextV2(true)
				_ = runtimeContextV2()
			case 5:
				setRuntimeModelConfig("plan", "fast", "aux")
				_, _, _ = runtimeModelConfig()
			}
		}(i)
	}
	wg.Wait()
}

func TestTurnPolicySelectionIsRequestLocal(t *testing.T) {
	setRuntimeModelConfig("plan-model", "fast-model", "")
	plan, fast, aux := runtimeModelConfig()
	t.Cleanup(func() { setRuntimeModelConfig(plan, fast, aux) })

	var wg sync.WaitGroup
	planSeen := make(chan string, 1)
	normalSeen := make(chan string, 1)
	block := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-block
		planSeen <- modelForTurnPolicy(turnPolicy{plan: true}, "main-model", "")
	}()
	go func() {
		defer wg.Done()
		<-block
		normalSeen <- modelForTurnPolicy(turnPolicy{}, "main-model", "continue")
	}()
	close(block)
	wg.Wait()

	if got := <-planSeen; got != "plan-model" {
		t.Fatalf("plan turn used %q", got)
	}
	if got := <-normalSeen; got != "fast-model" {
		t.Fatalf("normal turn used %q", got)
	}
}

func TestTurnPolicyToolVisibilityIsRequestLocal(t *testing.T) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	planTools := make(chan int, 1)
	normalTools := make(chan int, 1)
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		planTools <- len(currentTools(turnPolicy{plan: true}))
	}()
	go func() {
		defer wg.Done()
		<-start
		normalTools <- len(currentTools(turnPolicy{}))
	}()
	close(start)
	wg.Wait()
	if <-planTools >= <-normalTools {
		t.Fatal("plan tools must be more restricted than normal tools")
	}
}

func TestApprovalsWebConcurrentCancellation(t *testing.T) {
	approvals.mu.Lock()
	oldMode, oldPending := approvals.mode, approvals.pending
	approvals.mode = approvalWeb
	approvals.pending = nil
	approvals.mu.Unlock()
	t.Cleanup(func() {
		approvals.mu.Lock()
		approvals.mode, approvals.pending = oldMode, oldPending
		approvals.mu.Unlock()
	})
	startRuntimeForApprovalTest(t)

	for round := 0; round < 20; round++ {
		done := make(chan approvalDecision, 1)
		go func() { done <- approvals.requestWeb("approve?", "tool", true) }()

		// Wait until this request has published its pending id.
		var id string
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			approvals.mu.Lock()
			if approvals.pending != nil {
				id = approvals.pending.id
			}
			approvals.mu.Unlock()
			if id != "" {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if id == "" {
			t.Fatal("web approval never registered a pending request")
		}

		var wg sync.WaitGroup
		var wins atomic.Int32
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if approvals.answerWeb(id, approveOnce) == ApprovalAccepted {
					wins.Add(1)
				}
			}()
		}
		wg.Wait()
		if wins.Load() != 1 {
			t.Fatalf("round %d: %d answers accepted, want exactly 1", round, wins.Load())
		}
		select {
		case d := <-done:
			if d != approveOnce {
				t.Fatalf("decision = %v, want approveOnce", d)
			}
		case <-time.After(time.Second):
			t.Fatal("approval request did not return")
		}
		approvals.mu.Lock()
		pending := approvals.pending
		approvals.mu.Unlock()
		if pending != nil {
			t.Fatal("stale approval remained after answer")
		}
	}
}

func TestSessionControllersIsolateCheckpoints(t *testing.T) {
	old := checkpoints
	checkpoints = nil
	t.Cleanup(func() { checkpoints = old })
	oldOff := runtimeCheckpointsOff()
	setRuntimeCheckpointsOff(false)
	t.Cleanup(func() { setRuntimeCheckpointsOff(oldOff) })

	c1 := &SessionController{}
	c2 := &SessionController{}
	takeCheckpointInto(&c1.cp, initGitRepo(t), "first")
	takeCheckpointInto(&c2.cp, initGitRepo(t), "second")
	if len(c1.Checkpoints()) != 1 || len(c2.Checkpoints()) != 1 {
		t.Fatalf("setup checkpoints: c1=%d c2=%d", len(c1.Checkpoints()), len(c2.Checkpoints()))
	}
	c1.ClearCheckpoints()
	if got := len(c2.Checkpoints()); got != 1 {
		t.Fatalf("clearing one controller affected another: %d checkpoints", got)
	}
}
