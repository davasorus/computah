package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestEffortSelection(t *testing.T) {
	oldR, oldP := runtimeEfforts()
	t.Cleanup(func() { setRuntimeEfforts(oldR, oldP) })
	setRuntimeEfforts("low", "high")
	if currentReasoningEffort(turnPolicy{}) != "low" {
		t.Fatal("normal turns use the base effort")
	}
	if currentReasoningEffort(turnPolicy{plan: true}) != "high" {
		t.Fatal("plan mode uses its own effort")
	}
	setRuntimeEfforts("low", "")
	if currentReasoningEffort(turnPolicy{plan: true}) != "low" {
		t.Fatal("plan effort unset falls back to base")
	}
	setRuntimeEfforts("", "")
	req := ChatRequest{Model: "m", ReasoningEffort: currentReasoningEffort(turnPolicy{})}
	data, _ := json.Marshal(req)
	if strings.Contains(string(data), "reasoning_effort") {
		t.Fatalf("unset effort must omit the field entirely: %s", data)
	}
}
