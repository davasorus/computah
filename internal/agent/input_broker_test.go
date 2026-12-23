package agent

import (
	"context"
	"testing"
	"time"

	"github.com/davasorus/computah/internal/core"
)

// TestPTYBrowserSubmissionWakesIdlePrompt proves the real terminal read is
// interrupted by a browser submission rather than leaving it queued until
// the user presses Enter.
func TestPTYBrowserSubmissionWakesIdlePrompt(t *testing.T) {
	core.ResetBrowserIntakeForTest()
	t.Cleanup(core.ResetBrowserIntakeForTest)

	withPTYSession(t, func(typeInto func(string)) {
		type result struct {
			sub InputSubmission
			ok  bool
		}
		ch := make(chan result, 1)
		go func() {
			sub, ok := waitForInput(context.Background())
			ch <- result{sub: sub, ok: ok}
		}()

		// The PTY is idle at the prompt. The browser submission must cancel
		// the blocking editor read and return the queued prompt.
		time.Sleep(100 * time.Millisecond)
		want := "  /compact\nkeep this whitespace  "
		if !core.EnqueueBrowserSubmission(want) {
			t.Fatal("enqueue failed")
		}

		select {
		case got := <-ch:
			if !got.ok {
				t.Fatal("browser submission was not delivered")
			}
			if got.sub.Source != InputFromBrowser {
				t.Fatalf("source = %v, want browser", got.sub.Source)
			}
			if got.sub.Text != want {
				t.Fatalf("payload = %q, want %q", got.sub.Text, want)
			}
			kind, _ := ClassifySubmission(got.sub.Text, got.sub.Source)
			if kind != InputPrompt {
				t.Fatalf("browser payload classified as %v, want literal prompt", kind)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("idle TTY did not wake for a browser submission")
		}

		// The canceled reader is recreated for the next prompt. Typed input
		// must still work after the browser wake-up.
		go func() { time.Sleep(50 * time.Millisecond); typeInto("still typing\r") }()
		go func() {
			sub, ok := waitForInput(context.Background())
			ch <- result{sub: sub, ok: ok}
		}()
		select {
		case got := <-ch:
			if !got.ok || got.sub.Source != InputFromKeyboard || got.sub.Text != "still typing" {
				t.Fatalf("post-wake input = %+v", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("TTY did not recover after browser wake-up")
		}
	})
}

// TestBrowserSubmissionBeforeReadIsDelivered covers the race where a browser
// prompt is queued before the frontend starts waiting.
func TestBrowserSubmissionBeforeReadIsDelivered(t *testing.T) {
	core.ResetBrowserIntakeForTest()
	t.Cleanup(core.ResetBrowserIntakeForTest)

	const want = "  queued before read  "
	if !core.EnqueueBrowserSubmission(want) {
		t.Fatal("enqueue failed")
	}
	sub, ok := waitForInput(context.Background())
	if !ok || sub.Source != InputFromBrowser || sub.Text != want {
		t.Fatalf("waitForInput() = %+v, %v", sub, ok)
	}
}

func TestWaitForInputCanceledContextDoesNotDeliverBrowser(t *testing.T) {
	core.ResetBrowserIntakeForTest()
	t.Cleanup(core.ResetBrowserIntakeForTest)

	if !core.EnqueueBrowserSubmission("must not be delivered") {
		t.Fatal("enqueue failed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if sub, ok := waitForInput(ctx); ok || sub.Text != "" {
		t.Fatalf("waitForInput() = %+v, %v after cancellation", sub, ok)
	}
	if got := core.DrainBrowserSubmission(); got != "must not be delivered" {
		t.Fatalf("canceled wait consumed queued prompt %q", got)
	}
}

func TestClearActiveTTYReadCancelDropsStaleWake(t *testing.T) {
	activeTTYRead.Lock()
	oldCancel, oldPending := activeTTYRead.cancel, activeTTYRead.pending
	activeTTYRead.cancel, activeTTYRead.pending = nil, false
	activeTTYRead.Unlock()
	t.Cleanup(func() {
		activeTTYRead.Lock()
		activeTTYRead.cancel, activeTTYRead.pending = oldCancel, oldPending
		activeTTYRead.Unlock()
	})

	// Simulate a browser/context cancellation that happened while no prompt
	// was active, then the start of a fresh wait.
	cancelActiveTTYRead()
	clearActiveTTYReadCancel()

	called := 0
	setActiveTTYReadCancel(func() { called++ })
	defer clearActiveTTYReadCancel()
	if called != 0 {
		t.Fatal("stale wake canceled a fresh terminal read")
	}

	// A wake that arrives after a read is armed must still cancel it.
	cancelActiveTTYRead()
	if called != 1 {
		t.Fatalf("active read cancellation called %d times, want 1", called)
	}
}
