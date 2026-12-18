package stream

import (
	"io"
	"net/http"
	"time"
)

// MaxLineSize bounds one SSE line (including oversized data: payloads).
const MaxLineSize = 16 * 1024 * 1024

// FlushWriter writes to a ResponseWriter and flushes after each successful write.
type FlushWriter struct {
	W http.ResponseWriter
	F http.Flusher
}

func (w FlushWriter) Write(data []byte) (int, error) {
	n, err := w.W.Write(data)
	if n > 0 {
		w.F.Flush()
	}
	return n, err
}

// RelayStats is accounting observed while relaying an upstream SSE body.
type RelayStats struct {
	PromptTokens     *int
	CompletionTokens *int
	CacheReadTokens  *int
	CacheWriteTokens *int
	CachedTokens     *int
	ReasoningTokens  *int
	UsageSource      string
	Credits          *float64
	ConsumedCredits  *float64
	Model            string
	FinishReason     string
	FirstTokenAt     *time.Time
	SSEEventCount    int
	BytesRead        int64
	LastEvent        string
	SawDone          bool
}

// CountingReader tallies bytes read from an upstream body.
type CountingReader struct {
	Reader io.Reader
	bytes  int64
}

func (r *CountingReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.bytes += int64(n)
	return n, err
}

// Bytes returns the cumulative read count.
func (r *CountingReader) Bytes() int64 {
	if r == nil {
		return 0
	}
	return r.bytes
}

// WriteError marks a client-side disconnect / write failure during relay.
type WriteError struct {
	err error
}

// NewWriteError wraps a write failure as a client-disconnect signal.
func NewWriteError(err error) *WriteError {
	return &WriteError{err: err}
}

func (e *WriteError) Error() string {
	if e == nil || e.err == nil {
		return "stream write error"
	}
	return "stream write error: " + e.err.Error()
}

func (e *WriteError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}
