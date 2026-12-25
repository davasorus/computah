package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/davasorus/computah/internal/core"
)

// BenchmarkTUIStreamLongAnswer measures the full event-to-viewport path for
// a long streamed answer. It guards the TUI-3 budget: 2,000 lines must stay
// below 200 ms on the test machine.
func BenchmarkTUIStreamLongAnswer(b *testing.B) {
	for n := 0; n < b.N; n++ {
		m := newTUIModel(func(string) {}, nil, nil)
		m.width, m.height = 120, 40
		m.applySize()
		for i := 0; i < 2000; i++ {
			m.applyEvent(core.Event{
				Kind: core.EvAssistant,
				Text: fmt.Sprintf("line %04d %s", i, strings.Repeat("word ", 8)),
			})
		}
	}
}

// BenchmarkTUIStatusOverwrite checks that transient status updates do not
// scan or rebuild the transcript. The 100-line and 20,000-line cases must
// have similar costs.
func BenchmarkTUIStatusOverwrite(b *testing.B) {
	for _, lines := range []int{100, 20000} {
		b.Run(fmt.Sprint(lines), func(b *testing.B) {
			m := newTUIModel(func(string) {}, nil, nil)
			m.width, m.height = 120, 40
			m.applySize()
			m.lines = make([]string, lines)
			for i := range m.lines {
				m.lines[i] = fmt.Sprintf("line %04d", i)
			}
			m.reflow()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m.applyEvent(core.Event{
					Kind: core.EvOverwrite,
					Key:  "spinner",
					Text: fmt.Sprintf("frame %d", i),
				})
			}
		})
	}
}
