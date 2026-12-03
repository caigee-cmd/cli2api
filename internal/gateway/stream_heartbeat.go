package gateway

import (
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SSE heartbeat while waiting for the upstream response head.
//
// A streaming request normally goes silent between "client finished sending the
// body" and "upstream sent its first SSE frame". Two independent timers watch
// that gap and both can kill a healthy turn:
//
//   - Edge proxies with a fixed response budget abort the connection when the
//     origin has not produced a complete response in time. Cloudflare's 120s
//     Proxy Read Timeout is not configurable outside Enterprise, so waiting
//     for the upstream response head (or a long prefill) can exceed the whole
//     budget while the upstream is working normally.
//   - Clients time out an idle connection for the same reason.
//
// Committing the SSE headers early and emitting comment frames (`: keepalive`)
// turns that silence into observable traffic. Comment frames are ignored by
// every SSE parser, so a spec-following client cannot tell the difference.
//
// The cost: committing the headers forfeits the chance to answer with a real
// HTTP status. So the heartbeat arms a timer and only commits after `after`
// (default 20s). Fast failures (no routable account, quota, auth) still return
// their proper status code; only a genuinely slow attempt degrades to an
// in-stream error event, which every OpenAI-compatible client already handles.

const (
	// defaultHeartbeatAfter keeps fast failures on the normal HTTP-status path.
	defaultHeartbeatAfter = 20 * time.Second
	// defaultHeartbeatInterval stays well under a typical proxy idle window.
	defaultHeartbeatInterval = 10 * time.Second
	// heartbeatEnvAfter / heartbeatEnvInterval tune the timing without a rebuild.
	heartbeatEnvAfter    = "CLI2API_STREAM_HEARTBEAT_AFTER_MS"
	heartbeatEnvInterval = "CLI2API_STREAM_HEARTBEAT_INTERVAL_MS"
)

func resolveHeartbeatAfter() time.Duration {
	return resolveMillisEnv(heartbeatEnvAfter, defaultHeartbeatAfter, time.Second)
}

func resolveHeartbeatInterval() time.Duration {
	return resolveMillisEnv(heartbeatEnvInterval, defaultHeartbeatInterval, time.Second)
}

func resolveMillisEnv(name string, fallback, floor time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	ms, err := strconv.Atoi(raw)
	if err != nil || ms <= 0 {
		return fallback
	}
	d := time.Duration(ms) * time.Millisecond
	if d < floor {
		return floor
	}
	return d
}

// streamHeartbeat owns the early-commit decision and the comment-frame pump.
//
// The timer callback and the handler arbitrate ownership under mu. The timer
// owns the writer only if it starts before handoff retires it. The callback
// serially commits the headers and writes heartbeats, and handoff waits for
// it to finish before returning the writer to the handler.
//
// A nil *streamHeartbeat is a valid no-op value, which is what a writer that
// cannot flush gets.
type streamHeartbeat struct {
	w        http.ResponseWriter
	flusher  http.Flusher
	after    time.Duration
	interval time.Duration

	mu       sync.Mutex
	retired  bool
	timer    *time.Timer
	stop     chan struct{}
	done     chan struct{} // non-nil once the callback claims the writer
	writeErr error
}

// newStreamHeartbeat returns nil when the writer cannot flush, which leaves the
// original behaviour untouched.
func newStreamHeartbeat(w http.ResponseWriter) *streamHeartbeat {
	return newStreamHeartbeatWith(w, resolveHeartbeatAfter(), resolveHeartbeatInterval())
}

// newStreamHeartbeatWith is the test seam: explicit timings instead of the
// environment, so tests do not have to fight the 1s floor above.
func newStreamHeartbeatWith(w http.ResponseWriter, after, interval time.Duration) *streamHeartbeat {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil
	}
	if after <= 0 {
		after = defaultHeartbeatAfter
	}
	if interval <= 0 {
		interval = defaultHeartbeatInterval
	}
	return &streamHeartbeat{
		w:        w,
		flusher:  flusher,
		after:    after,
		interval: interval,
	}
}

// Arm starts the early-commit timer. setHeaders runs just before WriteHeader so
// the committed response still carries the SSE content type and cache
// directives.
func (h *streamHeartbeat) Arm(setHeaders func()) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.retired || h.timer != nil {
		return
	}
	h.timer = time.AfterFunc(h.after, func() {
		h.mu.Lock()
		if h.retired {
			h.mu.Unlock()
			return
		}
		h.stop = make(chan struct{})
		h.done = make(chan struct{})
		h.mu.Unlock()
		defer close(h.done)

		setHeaders()
		h.w.WriteHeader(http.StatusOK)
		h.flusher.Flush()
		h.pump()
	})
}

// Adopt hands the response to the real relay. It reports whether the timer had
// already committed the headers, in which case the caller must not set headers
// or call WriteHeader again.
func (h *streamHeartbeat) Adopt() bool {
	return h.handoff()
}

// Abandon retires the heartbeat on the error path and reports whether the
// headers were already committed. When they were, the failure can only be
// reported as an in-stream error event.
func (h *streamHeartbeat) Abandon() bool {
	return h.handoff()
}

// handoff retires the timer and checks ownership in the same critical section;
// otherwise the timer could claim the writer between the check and retirement.
func (h *streamHeartbeat) handoff() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	done := h.done
	if !h.retired {
		h.retired = true
		if done != nil {
			close(h.stop)
		} else if h.timer != nil {
			h.timer.Stop()
		}
	}
	h.mu.Unlock()

	if done != nil {
		// This includes any in-progress initial commit, not just the pump.
		<-done
	}
	return done != nil
}

// pump emits comment frames until handoff closes stop.
func (h *streamHeartbeat) pump() {
	ticker := time.NewTicker(h.interval)
	defer ticker.Stop()
	for {
		select {
		case <-h.stop:
			return
		case <-ticker.C:
			n, err := h.w.Write([]byte(": keepalive\n\n"))
			if err == nil && n < len(": keepalive\n\n") {
				err = io.ErrShortWrite
			}
			if err == nil {
				h.flusher.Flush()
			}
			if err != nil {
				h.mu.Lock()
				if h.writeErr == nil {
					h.writeErr = err
				}
				h.mu.Unlock()
				return
			}
		}
	}
}

// clientGone reports a heartbeat write failure so the handler can record the
// request as a client disconnect instead of an upstream failure.
func (h *streamHeartbeat) clientGone() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.writeErr
}
