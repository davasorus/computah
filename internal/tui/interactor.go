// TUI implementations of the shared frontend interfaces.
package tui

import (
	"context"

	"github.com/davasorus/computah/internal/agent"
)

// tuiInteractor routes interactive command questions through the Bubble Tea
// event loop. It is safe to call from a command goroutine: the request is
// sent to the program and the goroutine blocks until the user answers or the
// runtime stops.
type tuiInteractor struct {
	send func(interactionRequestMsg)
}

func (t *tuiInteractor) ask(ctx context.Context, req interactionRequestMsg) interactionAnswer {
	if t == nil || t.send == nil {
		return interactionAnswer{}
	}
	done := make(chan interactionAnswer, 1)
	req.resp = done
	t.send(req)
	select {
	case ans := <-done:
		return ans
	case <-ctx.Done():
		return interactionAnswer{}
	case <-agent.RuntimeDone():
		return interactionAnswer{}
	}
}

func (t *tuiInteractor) Text(ctx context.Context, prompt string) (string, bool) {
	ans := t.ask(ctx, interactionRequestMsg{kind: "text", prompt: prompt})
	return ans.text, ans.ok
}

func (t *tuiInteractor) Confirm(ctx context.Context, prompt string) bool {
	ans := t.ask(ctx, interactionRequestMsg{kind: "confirm", prompt: prompt})
	return ans.ok
}

func (t *tuiInteractor) Choose(ctx context.Context, prompt string, options []string) (int, bool) {
	ans := t.ask(ctx, interactionRequestMsg{kind: "choose", prompt: prompt, options: append([]string(nil), options...)})
	if !ans.ok || ans.idx < 0 || ans.idx >= len(options) {
		return -1, false
	}
	return ans.idx, true
}
