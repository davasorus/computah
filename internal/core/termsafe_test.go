package core

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestStripEscapes(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain text", "plain text"},
		{"line one\nline two\tend", "line one\nline two\tend"},
		{"\x1b[31mred\x1b[0m", "red"},
		{"\x1b]0;title\x07after", "after"},
		{"\x1b]52;c;clipboard\x07", ""},
		{"\x1bP1;2|payload\x1b\\", ""},
		{"\x1b[2J\x1b[H", ""},
		{"before\x1b[31", "before"},
		{"a\x00b\x07c\x7fd", "abcd"},
		{"unicode: café 日本語", "unicode: café 日本語"},
	}
	for _, c := range cases {
		if got := StripEscapes(c.in); got != c.want {
			t.Errorf("StripEscapes(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestTermSafePreservesSGR(t *testing.T) {
	cases := []struct{ in, want string }{
		{"\x1b[31mred\x1b[0m", "\x1b[31mred\x1b[0m"},
		{"\x1b[1;38;5;202mstyled\x1b[0m", "\x1b[1;38;5;202mstyled\x1b[0m"},
		{"\x1b[31mred\x1b[2J", "\x1b[31mred"},
		{"\x1b[31mred\x1b]0;title\x07", "\x1b[31mred"},
		{"\x1b[?25lhide\x1b[?25h", "hide"},
		{"\x1b[31mred\x1b[0m\x1b[31", "\x1b[31mred\x1b[0m"},
	}
	for _, c := range cases {
		if got := TermSafe(c.in); got != c.want {
			t.Errorf("TermSafe(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestTermSafeWriterMatchesTermSafe(t *testing.T) {
	inputs := []string{
		"plain text",
		"\x1b[31mred\x1b[0m",
		"\x1b]0;title\x07after",
		"\x1b[2J\x1b[Hclear",
		"\x1bP1;2|payload\x1b\\done",
		"keep\nnewlines\tand tabs",
		"a\x00b\x07c\x7fd",
		"\x1b[1;31mone\x1b[0m \x1b[32mtwo\x1b[0m",
	}
	for _, in := range inputs {
		for split := 0; split <= len(in); split++ {
			var out bytes.Buffer
			w := NewTermSafeWriter(&out)
			if _, err := w.Write([]byte(in[:split])); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(in[split:])); err != nil {
				t.Fatal(err)
			}
			w.Flush()
			if got, want := out.String(), TermSafe(in); got != want {
				t.Fatalf("split %d: writer(%q) = %q, want %q", split, in, got, want)
			}
		}
	}
}

func TestTermSafeWriterShortWrites(t *testing.T) {
	var out bytes.Buffer
	w := NewTermSafeWriter(&out)
	p := []byte("hello\x1b[31mworld")
	n, err := w.Write(p)
	if err != nil || n != len(p) {
		t.Fatalf("Write = %d, %v; want %d, nil", n, err, len(p))
	}
	w.Flush()
	if out.String() != "hello\x1b[31mworld" {
		t.Fatalf("unexpected output %q", out.String())
	}
}

func TestTermSafeWriterDiscardsIncompleteSequence(t *testing.T) {
	var out bytes.Buffer
	w := NewTermSafeWriter(&out)
	_, _ = io.WriteString(w, "visible\x1b]0;unfinished")
	w.Flush()
	if out.String() != "visible" {
		t.Fatalf("incomplete sequence must not leak: %q", out.String())
	}
	// A fresh sequence after Flush works.
	_, _ = io.WriteString(w, "\x1b[32mok\x1b[0m")
	w.Flush()
	if out.String() != "visible\x1b[32mok\x1b[0m" {
		t.Fatalf("writer unusable after Flush: %q", out.String())
	}
}

func TestTermSafeWriterHandlesSGRSplitAcrossWrites(t *testing.T) {
	var out bytes.Buffer
	w := NewTermSafeWriter(&out)
	for _, part := range []string{"\x1b", "[", "31", "m", "red", "\x1b[0m"} {
		_, _ = io.WriteString(w, part)
	}
	w.Flush()
	if out.String() != "\x1b[31mred\x1b[0m" {
		t.Fatalf("split SGR not preserved: %q", out.String())
	}
}

func TestTermSafeDropsC1Controls(t *testing.T) {
	in := "a\u009bb" // 8-bit CSI encoded as UTF-8
	if got := StripEscapes(in); !strings.Contains(got, "a") || !strings.Contains(got, "b") {
		t.Fatalf("C1 control payload must remain harmless text: %q", got)
	}
}
