package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/davasorus/computah/internal/core"
)

// ExecOutput is the final machine-readable result of a non-interactive run.
// Diagnostics stay on stderr; this structure is the only stdout payload.
type ExecOutput struct {
	Answer   string `json:"answer"`
	Session  string `json:"session,omitempty"`
	Model    string `json:"model"`
	ExitCode int    `json:"exit_code"`
	Error    string `json:"error,omitempty"`
}

// execEventSubscriber renders one-shot diagnostics without terminal wrapping.
// A pipe must receive complete lines, not a session path split at 80 columns.
type execEventSubscriber struct {
	w     io.Writer
	quiet bool
}

func (s execEventSubscriber) OnEvent(e Event) {
	if s.w == nil {
		return
	}
	if s.quiet && e.Kind != EvError {
		return
	}
	var text string
	switch e.Kind {
	case EvToolCall:
		text = "→ " + e.Tool
		if e.Text != "" {
			text += " " + e.Text
		}
	case EvToolDone:
		if e.Text == "" {
			return
		}
		text = e.Text
	case EvError, EvStatus, EvStats, EvLine:
		text = e.Text
	default:
		// Assistant tokens are rendered once at the end. Spinner, busy,
		// thinking, and approval events have no useful pipe representation.
		return
	}
	text = strings.TrimSpace(core.StripEscapes(text))
	if text != "" {
		_, _ = fmt.Fprintln(s.w, text)
	}
}

// finalAssistantAnswer returns the last assistant prose answer, skipping
// tool-call carriers and synthetic harness messages.
func finalAssistantAnswer(messages []Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role != "assistant" || m.Origin == OriginHarness {
			continue
		}
		if text := strings.TrimSpace(m.Content); text != "" {
			return m.Content
		}
	}
	return ""
}

func writeExecOutput(w io.Writer, format string, out ExecOutput) error {
	if w == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "text":
		answer := core.StripEscapes(out.Answer)
		if answer != "" {
			_, err := fmt.Fprintln(w, answer)
			return err
		}
		return nil
	case "json":
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		return enc.Encode(out)
	default:
		return fmt.Errorf("unsupported output format %q (want text or json)", format)
	}
}
