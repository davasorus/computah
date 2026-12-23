package agent

import (
	"testing"

	"github.com/davasorus/computah/internal/core"
)

func TestClassifySubmissionPreservesSourceAndPayload(t *testing.T) {
	cases := []struct {
		name   string
		text   string
		source InputSource
		kind   InputKind
		arg    string
	}{
		{name: "typed shell", text: "!git status", source: InputFromKeyboard, kind: InputShell, arg: "git status"},
		{name: "typed command", text: " /stats ", source: InputFromKeyboard, kind: InputCommand, arg: "/stats"},
		{name: "pasted shell", text: "!rm -rf .", source: InputFromPaste, kind: InputPrompt, arg: "!rm -rf ."},
		{name: "pasted command", text: "/compact", source: InputFromPaste, kind: InputPrompt, arg: "/compact"},
		{name: "browser command", text: "/compact", source: InputFromBrowser, kind: InputPrompt, arg: "/compact"},
		{name: "multiline file", text: "@secret.txt\nshow it", source: InputFromMultiline, kind: InputPrompt, arg: "@secret.txt\nshow it"},
		{name: "exact multiline", text: "  first\n\tsecond  ", source: InputFromPaste, kind: InputPrompt, arg: "  first\n\tsecond  "},
		{name: "blank", text: " \n\t", source: InputFromPaste, kind: InputBlank, arg: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, arg := ClassifySubmission(tc.text, tc.source)
			if kind != tc.kind || arg != tc.arg {
				t.Fatalf("ClassifySubmission(%q, %v) = (%v, %q), want (%v, %q)", tc.text, tc.source, kind, arg, tc.kind, tc.arg)
			}
		})
	}
}

func TestBrowserSubmissionNotifiesAndPreservesWhitespace(t *testing.T) {
	core.ResetBrowserIntakeForTest()
	t.Cleanup(core.ResetBrowserIntakeForTest)
	text := "  leading\ntrailing\t"
	if !core.EnqueueBrowserSubmission(text) {
		t.Fatal("enqueue failed")
	}
	select {
	case <-core.BrowserSubmissionWake():
	default:
		t.Fatal("enqueue did not wake an idle frontend")
	}
	if got := core.DrainBrowserSubmission(); got != text {
		t.Fatalf("queue payload = %q, want %q", got, text)
	}
	select {
	case <-core.BrowserSubmissionWake():
	default:
	}
}
