package agent

import "strings"

// InputKind classifies a submitted line so any front-end (REPL, TUI, headless
// web) routes it the same way.
type InputKind int

const (
	InputPrompt  InputKind = iota // normal message to the model
	InputShell                    // !cmd — run directly
	InputFile                     // @path — attach a file
	InputCommand                  // /cmd — slash command
	InputBlank                    // empty
)

// InputSource describes how a submission entered the agent. A paste is not
// authorization to run a shell command, attach a file, or execute a slash
// command. Callers must preserve the payload and let the source decide.
type InputSource int

const (
	InputFromKeyboard InputSource = iota
	InputFromPaste
	InputFromBrowser
	InputFromMultiline
)

// ClassifyInput preserves the historical behavior for a line typed in a
// terminal. New input paths should use ClassifySubmission with an explicit
// source rather than infer intent from the text alone.
func ClassifyInput(line string) (InputKind, string) {
	return ClassifySubmission(line, InputFromKeyboard)
}

// ClassifySubmission routes one complete submission. The returned payload is
// the original text except for a single-line keyboard shell, file, or command
// argument. Empty detection trims only a copy.
func ClassifySubmission(line string, source InputSource) (InputKind, string) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return InputBlank, ""
	}

	switch source {
	case InputFromPaste, InputFromBrowser, InputFromMultiline:
		// A paste can contain arbitrary code. Prefixes are display text, not
		// consent. Browser submissions use the same safe default.
		return InputPrompt, line
	}

	// Multi-line keyboard input is never a shell/file/command invocation.
	if strings.ContainsAny(line, "\r\n") {
		return InputPrompt, line
	}
	switch {
	case strings.HasPrefix(trimmed, "!"):
		return InputShell, strings.TrimSpace(trimmed[1:])
	case strings.HasPrefix(trimmed, "@"):
		return InputFile, strings.TrimSpace(trimmed[1:])
	case strings.HasPrefix(trimmed, "/"):
		return InputCommand, trimmed
	default:
		return InputPrompt, line
	}
}
