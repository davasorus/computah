// Interactor implementations shared by the REPL and non-interactive paths.
package agent

import (
	"context"
	"fmt"
	"strings"
)

// terminalInteractor asks questions through the existing terminal reader.
// It is the default for the REPL and for any controller call without an
// explicit frontend interactor.
type terminalInteractor struct{}

func (terminalInteractor) Text(_ context.Context, prompt string) (string, bool) {
	return askLine(prompt)
}

func (terminalInteractor) Confirm(ctx context.Context, prompt string) bool {
	ans, ok := terminalInteractor{}.Text(ctx, prompt)
	if !ok {
		return false
	}
	ans = strings.ToLower(strings.TrimSpace(ans))
	return ans == "y" || ans == "yes"
}

func (terminalInteractor) Choose(ctx context.Context, prompt string, options []string) (int, bool) {
	for i, opt := range options {
		fmt.Printf("  %d) %s\n", i+1, opt)
	}
	ans, ok := askLine(prompt)
	if !ok || strings.TrimSpace(ans) == "" {
		return -1, false
	}
	n := 0
	if _, err := fmt.Sscanf(strings.TrimSpace(ans), "%d", &n); err != nil || n < 1 || n > len(options) {
		return -1, false
	}
	return n - 1, true
}

// DeclinedInteractor refuses every question. Non-interactive callers use it
// so a command that requires a decision cannot block forever on stdin.
type DeclinedInteractor struct{}

func (DeclinedInteractor) Text(context.Context, string) (string, bool) { return "", false }
func (DeclinedInteractor) Confirm(context.Context, string) bool        { return false }
func (DeclinedInteractor) Choose(context.Context, string, []string) (int, bool) {
	return -1, false
}

// StatusInteractor is a test and automation seam. It answers each prompt
// from a queue, records the prompts, and falls back to decline.
type StatusInteractor struct {
	Answers []string
	Asked   []string
}

func (s *StatusInteractor) next(prompt string) (string, bool) {
	s.Asked = append(s.Asked, prompt)
	if len(s.Answers) == 0 {
		return "", false
	}
	ans := s.Answers[0]
	s.Answers = s.Answers[1:]
	return ans, true
}

func (s *StatusInteractor) Text(_ context.Context, prompt string) (string, bool) {
	return s.next(prompt)
}

func (s *StatusInteractor) Confirm(ctx context.Context, prompt string) bool {
	ans, ok := s.Text(ctx, prompt)
	ans = strings.ToLower(strings.TrimSpace(ans))
	return ok && (ans == "y" || ans == "yes")
}

func (s *StatusInteractor) Choose(ctx context.Context, prompt string, options []string) (int, bool) {
	ans, ok := s.Text(ctx, prompt)
	if !ok {
		return -1, false
	}
	n := 0
	if _, err := fmt.Sscanf(strings.TrimSpace(ans), "%d", &n); err != nil || n < 1 || n > len(options) {
		return -1, false
	}
	return n - 1, true
}
