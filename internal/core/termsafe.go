package core

import (
	"io"
	"strings"
)

// Terminal-output escape filtering.
//
// Model output, repository files, command output, and tool results are not
// trusted terminal programs. They must not be able to emit cursor movement,
// screen erasure, OSC clipboard/title writes, or other terminal control
// sequences. Two policies are provided:
//
//   - StripEscapes removes every escape sequence. Use it for untrusted text
//     that computah will style itself (markdown, diffs).
//   - TermSafe preserves SGR (Select Graphic Rendition, CSI ... m) color and
//     attribute sequences and removes everything else. Use it for output that
//     is already styled, such as computah's diff rendering or compiler output.
//
// Both preserve newlines, tabs, printable UTF-8, and ordinary text.

// StripEscapes removes terminal escape sequences and unsafe control bytes
// from s. It is the strict policy: no SGR styling survives.
func StripEscapes(s string) string { return sanitizeTerminal(s, false) }

// TermSafe removes terminal control sequences except SGR styling. It is
// intended for output that already carries trusted color markup.
func TermSafe(s string) string { return sanitizeTerminal(s, true) }

func sanitizeTerminal(s string, keepSGR bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == 0x1b:
			n, keep := consumeEscape(s[i:], keepSGR)
			if keep {
				b.WriteString(s[i : i+n])
			}
			i += n
		case c == '\n' || c == '\t':
			b.WriteByte(c)
			i++
		case c < 0x20 || c == 0x7f:
			i++
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

// consumeEscape parses one escape sequence at the start of s. It returns the
// number of bytes consumed and whether the sequence may be emitted.
func consumeEscape(s string, keepSGR bool) (int, bool) {
	if len(s) < 2 {
		return len(s), false // lone ESC
	}
	switch s[1] {
	case '[': // Control Sequence Introducer
		j := 2
		for j < len(s) && s[j] >= 0x30 && s[j] <= 0x3f { // parameters
			j++
		}
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f { // intermediates
			j++
		}
		if j < len(s) && s[j] >= 0x40 && s[j] <= 0x7e {
			return j + 1, keepSGR && s[j] == 'm'
		}
		if j >= len(s) {
			return len(s), false // unterminated CSI
		}
		// Malformed byte: consume the introducer and parameters, then let
		// the ordinary text path handle the remaining byte.
		return j, false
	case ']': // Operating System Command: BEL or ST terminated
		return consumeStringEscape(s, 2, true), false
	case 'P', 'X', '^', '_': // DCS, SOS, PM, APC: ST terminated
		return consumeStringEscape(s, 2, false), false
	}
	if s[1] >= 0x20 && s[1] <= 0x2f {
		// Escape with intermediate bytes (charset selection, DECALN, ...).
		j := 2
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
			j++
		}
		if j < len(s) && s[j] >= 0x30 && s[j] <= 0x7e {
			return j + 1, false
		}
		if j >= len(s) {
			return len(s), false
		}
		return j, false
	}
	if s[1] >= 0x30 && s[1] <= 0x7e {
		return 2, false // two-byte Fe escape (RIS, IND, HTS, ...)
	}
	return 1, false // ESC followed by an ordinary byte
}

func consumeStringEscape(s string, start int, allowBEL bool) int {
	for i := start; i < len(s); i++ {
		if allowBEL && s[i] == 0x07 {
			return i + 1
		}
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
			return i + 2 // ST
		}
	}
	return len(s) // unterminated: drop the rest
}

// TermSafeWriter is an io.Writer that filters terminal escapes from streamed
// bytes. It preserves SGR styling and handles escape sequences split across
// writes. Call Flush at end of input to discard an incomplete sequence.
type TermSafeWriter struct {
	w     io.Writer
	state termState
	seq   []byte
}

type termState uint8

const (
	termGround termState = iota
	termEscape
	termEscapeIntermediate
	termCSI
	termOSC
	termOSCEscape
	termString
	termStringEscape
)

// NewTermSafeWriter wraps w with streaming terminal-escape filtering.
func NewTermSafeWriter(w io.Writer) *TermSafeWriter { return &TermSafeWriter{w: w} }

func (t *TermSafeWriter) write(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	_, err := t.w.Write(p)
	return err
}

func (t *TermSafeWriter) reset() {
	t.state = termGround
	t.seq = t.seq[:0]
}

// Write implements io.Writer. It always reports len(p) consumed; terminal
// sanitization must not look like a short write to io.Copy or MultiWriter.
func (t *TermSafeWriter) Write(p []byte) (int, error) {
	for _, c := range p {
		switch t.state {
		case termGround:
			switch {
			case c == 0x1b:
				t.state = termEscape
				t.seq = append(t.seq[:0], c)
			case c == '\n' || c == '\t':
				if err := t.write([]byte{c}); err != nil {
					return len(p), err
				}
			case c < 0x20 || c == 0x7f:
				// drop unsafe control
			default:
				if err := t.write([]byte{c}); err != nil {
					return len(p), err
				}
			}
		case termEscape:
			t.seq = append(t.seq, c)
			switch {
			case c == '[':
				t.state = termCSI
			case c == ']':
				t.state = termOSC
			case c == 'P' || c == 'X' || c == '^' || c == '_':
				t.state = termString
			case c >= 0x20 && c <= 0x2f:
				t.state = termEscapeIntermediate
			default:
				t.reset()
			}
		case termEscapeIntermediate:
			t.seq = append(t.seq, c)
			switch {
			case c >= 0x30 && c <= 0x7e:
				t.reset()
			case c >= 0x20 && c <= 0x2f:
				// more intermediates
			default:
				t.reset()
			}
		case termCSI:
			t.seq = append(t.seq, c)
			switch {
			case c >= 0x40 && c <= 0x7e:
				if c == 'm' {
					if err := t.write(t.seq); err != nil {
						return len(p), err
					}
				}
				t.reset()
			case c >= 0x20 && c <= 0x3f:
				// parameter or intermediate byte
			default:
				t.reset() // malformed
			}
		case termOSC:
			switch c {
			case 0x07:
				t.reset()
			case 0x1b:
				t.state = termOSCEscape
			}
		case termOSCEscape:
			switch c {
			case '\\':
				t.reset()
			case 0x1b:
				// stay in OSCEscape
			default:
				t.state = termOSC
			}
		case termString:
			if c == 0x1b {
				t.state = termStringEscape
			}
		case termStringEscape:
			switch c {
			case '\\':
				t.reset()
			case 0x1b:
				// stay in stringEscape
			default:
				t.state = termString
			}
		}
	}
	return len(p), nil
}

// Flush drops an incomplete trailing escape sequence. It does not close the
// underlying writer.
func (t *TermSafeWriter) Flush() { t.reset() }
