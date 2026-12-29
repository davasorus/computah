// Headless mode — the agent driven solely from the web dashboard.
//
// No terminal reader, no TUI. The loop blocks on browser submissions and
// runs each as a turn, with all output flowing through the event core.Bus to
// the dashboard's SSE stream. This is the intended shape for "run it on a
// box, interact from a browser (phone, laptop) on the LAN": there's no human
// at the terminal, so there's nothing to select against — the browser queue
// is the only input source, which makes this the simplest and most robust of
// the three front-end paths.
//
// Browser submissions are literal prompts, not shell, file, or slash-command
// authorization. SessionController owns the canonical transcript, checkpoint,
// verify loop, lifecycle hooks, and persistence.
package web

import (
	"context"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/core"
)

// RunHeadless drives the shared SessionController from browser submissions.
// It is an adapter only: it owns no transcript and does not implement a
// separate turn, verify, shell, or persistence lifecycle.
func RunHeadless(baseURL, model string, sb *agent.Sandbox, st *agent.SessionStore, messages []core.Message) {
	// Headless has no terminal, so tool approvals must go to the browser.
	agent.SetApprovalWeb()
	agent.StartRuntime()
	defer agent.CancelRuntime()
	core.SetBrowserIntake(true)
	defer core.SetBrowserIntake(false)

	// The browser renders structured bus events. Discard direct terminal
	// output so engine writes cannot corrupt the headless process output.
	restoreSink := agent.SetOutputSink(agent.NewWriterOutputSink(io.Discard, false))
	defer restoreSink()

	core.EmitStatus("headless: no terminal UI — drive from the dashboard at the served address")
	core.EmitLine("headless mode: open the dashboard to interact. Ctrl+C to quit.")

	// Signals stop intake and cancel the runtime. Controller shutdown waits
	// for the active operation to unwind, then persists the canonical state.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sig)
	go func() {
		select {
		case <-sig:
			core.EmitStatus("headless: shutting down — stopping intake and cancelling work…")
			core.SetBrowserIntake(false)
			agent.CancelRuntime()
		case <-agent.RuntimeDone():
		}
	}()

	ctrl := agent.NewSessionController(baseURL, model, sb, st, messages)
	agent.SetActiveController(ctrl)
	defer agent.SetActiveController(nil)
	defer func() {
		ctrl.Shutdown()
		ShutdownDashboard()
		if st.HasTranscript() {
			core.EmitStatus("session saved: " + st.Path() + " — resume with: computah run --resume latest")
		}
	}()

	for {
		select {
		case <-agent.RuntimeDone():
			return
		case <-core.BrowserIntakeDone():
			return
		case text := <-core.BrowserSubmissions:
			if strings.TrimSpace(text) == "" {
				continue
			}
			result := ctrl.SubmitInput(text, agent.InputFromBrowser)
			if !result.Handled {
				core.EmitStatus("  " + text + " — this command is not available in headless mode")
				continue
			}
			if agent.RuntimeStopped() {
				return
			}
			if result.Err != nil && result.Err != context.Canceled {
				core.EmitError(result.Err.Error())
			}
		}
	}
}
