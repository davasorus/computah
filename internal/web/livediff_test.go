package web

import (
	"strings"
	"testing"
)

// TestDashboardHasDiffRendering asserts the live-diff rendering pieces are all
// present in the dashboard assets: the CSS classes for colored diff lines and
// the JS functions that detect and render a diff block. A browser can't be
// driven here, so this guards that the wiring isn't accidentally removed.
func TestDashboardHasDiffRendering(t *testing.T) {
	cssNeedles := []string{".diff .dl.add", ".diff .dl.del", ".diff .dl.hunk"}
	for _, n := range cssNeedles {
		if !strings.Contains(dashHTML, n) {
			t.Errorf("dashboard HTML missing diff-rendering piece: %q", n)
		}
	}
	jsNeedles := []string{
		"function looksLikeDiff",   // detector
		"function renderDiffBlock", // renderer
		"ev.meta.raw === '1'",      // the raw-diff branch in the event handler
	}
	for _, n := range jsNeedles {
		if !strings.Contains(dashJS, n) {
			t.Errorf("dashboard script missing diff-rendering piece: %q", n)
		}
	}
}

// TestDashboardDiffUsesTextContent guards the XSS-safety choice: diff lines are
// rendered through the textContent-based DOM helper, so model-controlled diff
// content is never parsed as HTML.
func TestDashboardDiffUsesTextContent(t *testing.T) {
	idx := strings.Index(dashJS, "function renderDiffBlock")
	if idx < 0 {
		t.Fatal("renderDiffBlock not found")
	}
	fnBody := dashJS[idx : idx+700]
	if !strings.Contains(fnBody, "el('span', cls") {
		t.Error("renderDiffBlock should use the DOM helper for safe escaping")
	}
	if strings.Contains(fnBody, "innerHTML") {
		t.Error("renderDiffBlock must not use innerHTML (XSS risk with diff content)")
	}
	if !strings.Contains(dashJS, "node.textContent = String(text)") {
		t.Error("DOM text helper must assign textContent")
	}
}
