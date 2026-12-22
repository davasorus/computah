package md

import (
	"io"
	"strings"
	"testing"
)

// BenchmarkWriterLongLine streams one very long line in small chunks. The
// old implementation rescanned the entire buffered prefix on every token;
// the incremental scan must stay linear.
func BenchmarkWriterLongLine(b *testing.B) {
	const line = "the quick brown fox jumps over the lazy dog"
	chunk := strings.Repeat(line, 256) // ~11 KiB per write
	for i := 0; i < b.N; i++ {
		w := NewMDWriterWithOptions(io.Discard, false, func(string) {})
		for j := 0; j < 512; j++ {
			w.Write(chunk)
		}
		w.Write("\n")
		w.Flush()
	}
}

// BenchmarkWriterManyLines streams many short lines.
func BenchmarkWriterManyLines(b *testing.B) {
	chunk := strings.Repeat("a short prose line\n", 64)
	for i := 0; i < b.N; i++ {
		w := NewMDWriterWithOptions(io.Discard, false, func(string) {})
		for j := 0; j < 64; j++ {
			w.Write(chunk)
		}
		w.Flush()
	}
}
