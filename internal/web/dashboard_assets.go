package web

import _ "embed"

// dashboard.js is served as a same-origin static asset so the dashboard CSP
// can forbid inline script. Keep model and transcript data out of this file.
//
//go:embed dashboard.js
var dashJS string
