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

// Flush implements http.Flusher so terminal SSE frames written through a
// FlushWriter can still force a final flush after an error event.
func (w FlushWriter) Flush() {
	if w.F != nil {
		w.F.Flush()
	}
}

// RelayStats is accounting observed while relaying an upstream SSE body.
type RelayStats struct {
	PromptTokens           *int
	CompletionTokens       *int
	CacheReadTokens        *int
	CacheWriteTokens       *int
	CachedTokens           *int
	ReasoningTokens        *int
	UsageSource            string
	Credits                *float64
	ConsumedCredits        *float64
	Model                  string
	FinishReason           string
	FirstTokenAt           *time.Time
	SSEEventCount          int
	BytesRead              int64
	LastEvent              string
	SawDone                bool
	SawUpstreamDone        bool
	GatewaySynthesizedDone bool
	SawOutput              bool
	DoneBeforeFinish       bool
}

// MergeUsage copies the non-nil accounting fields from incoming onto stats,
// keeping values an earlier usage frame already captured when a later frame
// leaves those fields absent. SSE usage frames are cumulative, but some
// upstreams emit an early frame carrying cache tokens and a final frame that
// omits them; replacing the whole struct would silently drop the earlier
// cache-hit reading.
func (s *RelayStats) MergeUsage(incoming RelayStats) {
	if s == nil {
		return
	}
	if incoming.PromptTokens != nil {
		s.PromptTokens = incoming.PromptTokens
	}
	if incoming.CompletionTokens != nil {
		s.CompletionTokens = incoming.CompletionTokens
	}
	if incoming.CacheReadTokens != nil {
		s.CacheReadTokens = incoming.CacheReadTokens
	}
	if incoming.CacheWriteTokens != nil {
		s.CacheWriteTokens = incoming.CacheWriteTokens
	}
	if incoming.CachedTokens != nil {
		s.CachedTokens = incoming.CachedTokens
	}
	if incoming.ReasoningTokens != nil {
		s.ReasoningTokens = incoming.ReasoningTokens
	}
	if incoming.Credits != nil {
		s.Credits = incoming.Credits
	}
	if incoming.ConsumedCredits != nil {
		s.ConsumedCredits = incoming.ConsumedCredits
	}
	if incoming.UsageSource != "" {
		s.UsageSource = incoming.UsageSource
	}
	if incoming.Model != "" {
		s.Model = incoming.Model
	}
	if incoming.FinishReason != "" {
		s.FinishReason = incoming.FinishReason
	}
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
