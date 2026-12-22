package agent

import (
	"bytes"
	"fmt"
	"sync"
)

// tailBuffer keeps only the last limit bytes written to it. Shell commands can
// produce unbounded output; without a bounded writer, a noisy build would be
// buffered in full before the final tail truncation. os/exec may write stdout
// and stderr from separate goroutines, so access is synchronized.
type tailBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
	total int64
}

func newTailBuffer(limit int) *tailBuffer {
	if limit < 1 {
		limit = 1
	}
	return &tailBuffer{limit: limit}
}

func (w *tailBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.total += int64(len(p))
	_, _ = w.buf.Write(p)
	// Trim in batches, not per write: repeated one-byte writes must not copy
	// the retained tail on every call.
	if w.buf.Len() > 2*w.limit {
		w.trimLocked()
	}
	return len(p), nil
}

func (w *tailBuffer) trimLocked() {
	if w.buf.Len() <= w.limit {
		return
	}
	keep := append([]byte(nil), w.buf.Bytes()[w.buf.Len()-w.limit:]...)
	w.buf.Reset()
	_, _ = w.buf.Write(keep)
}

// String returns the bounded tail, prefixed with a truncation marker when
// bytes were discarded.
func (w *tailBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.trimLocked()
	s := w.buf.String()
	if w.total > int64(w.limit) {
		return fmt.Sprintf("...[earlier output truncated; showing last %dKB]\n%s", w.limit/1024, s)
	}
	return s
}

// Total reports every byte written, including discarded bytes.
func (w *tailBuffer) Total() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.total
}
