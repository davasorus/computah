package web

import (
	_ "embed"
	"net/http"
)

// Dashboard assets. The page loads render.js, approval.js, sessions.js,
// stream.js, and dashboard.js from the same origin. Each file publishes its
// API on globalThis.Computah, so no build step is needed (WEB-10).
//
//go:embed dashboard.js
var dashJSEntry string

//go:embed render.js
var dashRenderJS string

//go:embed approval.js
var dashApprovalJS string

//go:embed sessions.js
var dashSessionsJS string

//go:embed stream.js
var dashStreamJS string

var dashboardAssets = map[string]string{
	"dashboard.js": dashBundle,
	"render.js":    dashRenderJS,
	"approval.js":  dashApprovalJS,
	"sessions.js":  dashSessionsJS,
	"stream.js":    dashStreamJS,
}

// dashJS is a classic-script bundle used by tests. Each source file is an
// IIFE that publishes on globalThis.Computah, so concatenation is safe.
var dashJS = dashBundle

// dashBundle is the browser entry point. It loads the shared modules, then
// starts the application only after all of them are defined.
var dashBundle = "\n" + dashRenderJS + "\n" + dashApprovalJS + "\n" +
	dashSessionsJS + "\n" + dashStreamJS + "\n" + dashJSEntry

func dashAssetHandler(w http.ResponseWriter, r *http.Request, name string) {
	body, ok := dashboardAssets[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write([]byte(body))
}
