package agent

import (
	"io"
	"os"
	"sync"
)

// OutputSink is the process-local destination for human-readable engine
// output. Frontends inject a sink so the engine never writes to os.Stdout
// directly. Rich subscribers still receive structured events through core.Bus.
type OutputSink interface {
	io.Writer
	IsTerminal() bool
}

type stdoutSink struct {
	mu  sync.Mutex
	out io.Writer
}

func (s *stdoutSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.out.Write(p)
}

func (s *stdoutSink) IsTerminal() bool { return useColor }

func SetLiveStreamSuppressed(suppress bool) func() {
	liveStreamState.Lock()
	old := liveStreamState.suppress
	liveStreamState.suppress = suppress
	liveStreamState.Unlock()
	return func() {
		liveStreamState.Lock()
		liveStreamState.suppress = old
		liveStreamState.Unlock()
	}
}

func liveStreamSuppressed() bool {
	liveStreamState.RLock()
	defer liveStreamState.RUnlock()
	return liveStreamState.suppress
}

var liveStreamState struct {
	sync.RWMutex
	suppress bool
}

var outputState struct {
	sync.RWMutex
	sink OutputSink
}

func init() {
	outputState.sink = &stdoutSink{out: os.Stdout}
}

// SetOutputSink installs the engine output destination. A nil sink restores
// process stdout. The returned function restores the previous sink.
//
// The swap is safe while a turn writes. EngineWriter resolves the active sink
// per write, so a frontend can install its output policy before it starts
// operations and restore the prior policy during shutdown.
func SetOutputSink(sink OutputSink) func() {
	if sink == nil {
		sink = &stdoutSink{out: os.Stdout}
	}
	outputState.Lock()
	old := outputState.sink
	outputState.sink = sink
	outputState.Unlock()
	return func() {
		outputState.Lock()
		outputState.sink = old
		outputState.Unlock()
	}
}

// EngineWriter returns a stable writer that targets the current sink.
func EngineWriter() io.Writer { return sinkWriter{} }

type sinkWriter struct{}

func (sinkWriter) Write(p []byte) (int, error) {
	outputState.RLock()
	s := outputState.sink
	outputState.RUnlock()
	return s.Write(p)
}

func outputIsTerminal() bool {
	outputState.RLock()
	defer outputState.RUnlock()
	return outputState.sink.IsTerminal()
}

func outputText(text string) {
	_, _ = io.WriteString(EngineWriter(), text)
}

func outputLine(text string) {
	_, _ = io.WriteString(EngineWriter(), text+"\n")
}

// NewWriterOutputSink adapts a writer into an OutputSink. Frontends use it to
// discard direct output when they render structured events themselves.
func NewWriterOutputSink(w io.Writer, terminal bool) OutputSink {
	return &writerSink{out: w, terminal: terminal}
}

type writerSink struct {
	mu       sync.Mutex
	out      io.Writer
	terminal bool
}

func (s *writerSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.out == nil {
		return len(p), nil
	}
	return s.out.Write(p)
}

func (s *writerSink) IsTerminal() bool { return s.terminal }
