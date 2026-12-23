package core

import "sync"

// BrowserSubmissions carries prompts submitted from the web dashboard into the
// agent loop. It lives in core so the web package (producer) and the engine /
// tui (consumers) can share it without importing each other — the same neutral
// role the event bus plays.
//
// The channel is intentionally never closed. Closing it races dashboard
// producers and can panic a sender. Intake is controlled separately by the
// gate below; existing consumers can drain and exit without receiving a
// zero-value prompt from a closed channel.
var BrowserSubmissions = make(chan string, 16)

type browserIntakeGate struct {
	mu   sync.RWMutex
	open bool
	done chan struct{}
}

var browserIntake = browserIntakeGate{open: true, done: make(chan struct{})}

// SetBrowserIntake enables or disables new browser submissions. Disabling
// intake signals all current consumers through BrowserIntakeDone. The data
// channel stays open so concurrent HTTP producers cannot panic.
func SetBrowserIntake(open bool) {
	browserIntake.mu.Lock()
	defer browserIntake.mu.Unlock()
	if browserIntake.open == open {
		return
	}
	browserIntake.open = open
	if open {
		browserIntake.done = make(chan struct{})
		return
	}
	close(browserIntake.done)
}

// BrowserIntakeDone closes when browser submission intake stops. Consumers
// should prefer this signal over closing or draining BrowserSubmissions.
func BrowserIntakeDone() <-chan struct{} {
	browserIntake.mu.RLock()
	defer browserIntake.mu.RUnlock()
	return browserIntake.done
}

// BrowserIntakeOpen reports whether new browser submissions are accepted.
func BrowserIntakeOpen() bool {
	browserIntake.mu.RLock()
	defer browserIntake.mu.RUnlock()
	return browserIntake.open
}

func EnqueueBrowserSubmission(text string) bool {
	browserIntake.mu.RLock()
	defer browserIntake.mu.RUnlock()
	if !browserIntake.open {
		return false
	}
	select {
	case BrowserSubmissions <- text:
		notifyBrowserSubmission()
		return true
	default:
		return false
	}
}

// browserWake is a level-triggered notification. A receiver may coalesce
// multiple queued submissions into one wake-up; the queue remains the source
// of truth.
var browserWake = make(chan struct{}, 1)

func notifyBrowserSubmission() {
	select {
	case browserWake <- struct{}{}:
	default:
	}
}

// BrowserSubmissionWake returns the signal used by an idle frontend to wait
// for work without polling or closing the submission channel.
func BrowserSubmissionWake() <-chan struct{} { return browserWake }

// DrainBrowserSubmission returns a queued browser prompt if one is waiting,
// or "" immediately if none. Non-blocking.
func DrainBrowserSubmission() string {
	select {
	case s := <-BrowserSubmissions:
		return s
	default:
		return ""
	}
}

// ResetBrowserIntakeForTest restores the process-global gate and drains the
// queue. It is intended only for tests; production code uses
// SetBrowserIntake.
func ResetBrowserIntakeForTest() {
	for DrainBrowserSubmission() != "" {
	}
	browserIntake.mu.Lock()
	browserIntake.open = true
	browserIntake.done = make(chan struct{})
	browserIntake.mu.Unlock()
}
