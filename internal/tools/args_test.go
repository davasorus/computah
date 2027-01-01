package tools

import (
	"strings"
	"testing"
)

func TestDecodeArguments(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want map[string]any
	}{
		{name: "object", raw: `{"path":"a.txt"}`, want: map[string]any{"path": "a.txt"}},
		{name: "whitespace", raw: " \n\t", want: nil},
		{name: "empty", raw: "", want: nil},
		{name: "malformed", raw: `{"path":`, want: nil},
		{name: "null object", raw: `null`, want: map[string]any{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeArguments("probe", tc.raw)
			if tc.want == nil {
				if err == nil || !strings.Contains(err.Error(), "not valid JSON") {
					t.Fatalf("error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("args = %#v, want %#v", got, tc.want)
			}
			for key, value := range tc.want {
				if got[key] != value {
					t.Fatalf("args = %#v, want %#v", got, tc.want)
				}
			}
		})
	}
}

func TestValidateRequired(t *testing.T) {
	if refusal := ValidateRequired("probe", []string{"path"}, nil, map[string]any{}); refusal == "" {
		t.Fatal("missing explicit required argument was accepted")
	}
	raw := map[string]any{"required": []any{"path"}}
	if refusal := ValidateRequired("probe", nil, raw, map[string]any{}); refusal == "" {
		t.Fatal("missing raw-schema required argument was accepted")
	}
	if refusal := ValidateRequired("probe", []string{"path"}, nil, map[string]any{"path": ""}); refusal != "" {
		t.Fatalf("present argument was rejected: %s", refusal)
	}
}

func TestCapResult(t *testing.T) {
	if got := CapResult("short"); got != "short" {
		t.Fatalf("short result changed: %q", got)
	}
	large := strings.Repeat("x", resultLimit+1)
	got := CapResult(large)
	if len(got) != resultLimit+len(resultNote) {
		t.Fatalf("truncated result length = %d", len(got))
	}
	if !strings.HasSuffix(got, resultNote) {
		t.Fatalf("truncated result lacks note: %q", got[len(got)-40:])
	}
}
