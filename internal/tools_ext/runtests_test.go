package toolsext

import "testing"

func TestTestPattern(t *testing.T) {
	cases := map[string]string{
		"":                 "./...",
		"   ":              "./...",
		"internal/agent":   "./internal/agent",
		"./internal/core":  "./internal/core",
		"/abs/path":        "/abs/path",
		"  internal/web  ": "./internal/web",
	}
	for in, want := range cases {
		if got := testPattern(in); got != want {
			t.Errorf("testPattern(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTestPatternArgRejectsInjection(t *testing.T) {
	bad := []string{
		"./...; touch /tmp/pwned",
		"./internal/agent -run=TestX",
		"-run=TestX",
		"-exec=evil",
		"./pkg\t./other",
		"./pkg\n./other",
		"$(touch /tmp/pwned)",
		"`touch /tmp/pwned`",
	}
	for _, in := range bad {
		if got, err := testPatternArg(in); err == nil {
			t.Errorf("testPatternArg(%q) = %q, want rejection", in, got)
		}
	}
	good := map[string]string{
		"":               "./...",
		"internal/agent": "./internal/agent",
		"./...":          "./...",
	}
	for in, want := range good {
		got, err := testPatternArg(in)
		if err != nil || got != want {
			t.Errorf("testPatternArg(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}
