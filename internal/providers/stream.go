package providers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrStreamIdle means the upstream answered, then stopped producing bytes
// inside the stream. It wraps ErrFirstByteTimeout because both are upstream
// hangs that must fail over before the gateway commits to a client response;
// keeping ErrFirstByteTimeout in the chain preserves every existing classifier
// and caller that already understands the older sentinel.
var ErrStreamIdle = fmt.Errorf("%w: stream idle timeout", ErrFirstByteTimeout)

// ErrNonStreamTimeout means a buffered (stream=false) attempt did not finish
// inside its total deadline. It is upstream unavailability, not a client
// cancellation, so the executor must fail over.
var ErrNonStreamTimeout = errors.New("non-stream timeout")

const (
	DefaultStreamFirstByteTimeout = 90 * time.Second
	DefaultStreamIdleTimeout      = 90 * time.Second
	DefaultNonStreamTimeout       = 15 * time.Minute
)

// ResolveStreamFirstByteTimeout bounds both the response head and the first
// meaningful SSE event of one streaming attempt. CLI2API_STREAM_TTFB_MS is the
// cross-provider knob; QODER_STREAM_TTFB_MS stays as a compatibility fallback
// for deployments that already tuned it.
func ResolveStreamFirstByteTimeout() time.Duration {
	if value := durationFromEnv("CLI2API_STREAM_TTFB_MS", 5*time.Second); value > 0 {
		return value
	}
	if value := durationFromEnv("QODER_STREAM_TTFB_MS", 5*time.Second); value > 0 {
		return value
	}
	// Unset env must still bound a hung upstream so the route can fail over;
	// zero remains available when callers set StreamFirstByte explicitly.
	return DefaultStreamFirstByteTimeout
}

func ResolveStreamIdleTimeout() time.Duration {
	if value := durationFromEnv("CLI2API_STREAM_IDLE_MS", 10*time.Second); value > 0 {
		return value
	}
	return DefaultStreamIdleTimeout
}

func ResolveNonStreamTimeout() time.Duration {
	if value := durationFromEnv("CLI2API_NONSTREAM_TIMEOUT_MS", 30*time.Second); value > 0 {
		return value
	}
	return DefaultNonStreamTimeout
}

// ResolveStreamFirstByteTimeoutOverride keeps provider-specific tuning
// variables working without letting them drift to a different default from the
// global policy. An unset or invalid override falls through to the shared
// resolver, so one environment variable governs every provider by default.
func ResolveStreamFirstByteTimeoutOverride(env string) time.Duration {
	if value := durationFromEnv(env, 5*time.Second); value > 0 {
		return value
	}
	return ResolveStreamFirstByteTimeout()
}

func ResolveStreamIdleTimeoutOverride(env string) time.Duration {
	if value := durationFromEnv(env, 10*time.Second); value > 0 {
		return value
	}
	return ResolveStreamIdleTimeout()
}

func ResolveNonStreamTimeoutOverride(env string) time.Duration {
	if value := durationFromEnv(env, 30*time.Second); value > 0 {
		return value
	}
	return ResolveNonStreamTimeout()
}

func durationFromEnv(name string, floor time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0
	}
	ms, err := strconv.Atoi(raw)
	if err != nil || ms <= 0 {
		return 0
	}
	value := time.Duration(ms) * time.Millisecond
	if value < floor {
		return floor
	}
	return value
}

// HeadDeadline bounds the wait for response headers of one attempt. It is
// distinct from an idle body deadline: once the head arrives the timer is
// disarmed and the stream may run for as long as it keeps producing bytes.
//
// The state machine closes the race the old per-provider helpers had: a timer
// that fires at the same moment the head arrives can no longer cancel a body
// the caller already accepted.
type HeadDeadline struct {
	parent  context.Context
	ctx     context.Context
	cancel  context.CancelFunc
	timeout time.Duration

	mu    sync.Mutex
	state uint8
	timer *time.Timer
}

const (
	headWaiting uint8 = iota
	headDone
	headTimedOut
)

func NewHeadDeadline(parent context.Context, timeout time.Duration) (*HeadDeadline, context.Context) {
	if parent == nil {
		parent = context.Background()
	}
	guard := &HeadDeadline{parent: parent, ctx: parent, timeout: timeout}
	if timeout <= 0 {
		guard.state = headDone
		return guard, parent
	}
	ctx, cancel := context.WithCancel(parent)
	guard.ctx = ctx
	guard.cancel = cancel
	guard.timer = time.AfterFunc(timeout, func() {
		guard.mu.Lock()
		if guard.state != headWaiting {
			guard.mu.Unlock()
			return
		}
		guard.state = headTimedOut
		guard.mu.Unlock()
		cancel()
	})
	return guard, ctx
}

// Complete turns the attempt result into either a replayable response whose
// body cancels the deadline on Close, or an error that always reports a head
// timeout as ErrFirstByteTimeout even if the HTTP stack surfaced it as
// context.Canceled. A parent cancellation is returned untouched so the executor
// can distinguish a client disconnect from an upstream hang.
func (g *HeadDeadline) Complete(resp *http.Response, err error) (*http.Response, error) {
	if g == nil {
		return resp, err
	}
	g.mu.Lock()
	if g.state == headWaiting {
		g.state = headDone
		if g.timer != nil {
			g.timer.Stop()
		}
	}
	timedOut := g.state == headTimedOut
	g.mu.Unlock()

	if timedOut {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if g.cancel != nil {
			g.cancel()
		}
		if g.parent.Err() == nil {
			return nil, fmt.Errorf("%w: no response head within %s", ErrFirstByteTimeout, g.timeout)
		}
		return nil, g.parent.Err()
	}
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if g.cancel != nil {
			g.cancel()
		}
		return nil, err
	}
	if resp != nil && resp.Body != nil && g.cancel != nil {
		resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, cancel: g.cancel}
	}
	return resp, nil
}

// DoWithFirstByteTimeout is the shared implementation for every adapter that
// needs a bounded response-head wait without imposing a total stream timeout.
func DoWithFirstByteTimeout(client *http.Client, req *http.Request, timeout time.Duration) (*http.Response, error) {
	if client == nil {
		client = DefaultHTTPClient()
	}
	guard, ctx := NewHeadDeadline(req.Context(), timeout)
	resp, err := client.Do(req.WithContext(ctx))
	return guard.Complete(resp, err)
}

type cancelOnCloseBody struct {
	io.ReadCloser
	once   sync.Once
	cancel context.CancelFunc
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() {
		if b.cancel != nil {
			b.cancel()
		}
	})
	return err
}

// CollectedBody applies the shared stream-idle guard to a response body that a
// provider forces to SSE and collects inside ChatNonStream. A stalled body then
// fails with ErrStreamIdle within the same idle window the streaming relay
// uses, instead of waiting for the executor's much longer NonStreamTimeout. A
// non-positive timeout resolves CLI2API_STREAM_IDLE_MS (default 90s); a nil
// response or body is a no-op.
func CollectedBody(resp *http.Response, timeout time.Duration) *http.Response {
	if resp == nil || resp.Body == nil {
		return resp
	}
	if timeout <= 0 {
		timeout = ResolveStreamIdleTimeout()
	}
	if timeout <= 0 {
		return resp
	}
	resp.Body = NewIdleBody(resp.Body, timeout)
	return resp
}

// IdleBody turns a stream that stops producing bytes into ErrStreamIdle. The
// timer resets on every successful read, so a long but progressing answer is
// unaffected. Close stops the timer and is idempotent.
type IdleBody struct {
	rc      io.ReadCloser
	timeout time.Duration

	mu       sync.Mutex
	timer    *time.Timer
	closed   bool
	timedOut bool
}

func NewIdleBody(rc io.ReadCloser, timeout time.Duration) io.ReadCloser {
	if rc == nil || timeout <= 0 {
		return rc
	}
	body := &IdleBody{rc: rc, timeout: timeout}
	body.timer = time.AfterFunc(timeout, body.expire)
	return body
}

func (b *IdleBody) expire() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.timedOut = true
	b.mu.Unlock()
	_ = b.rc.Close()
}

func (b *IdleBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 {
		b.mu.Lock()
		if !b.closed && !b.timedOut && b.timer != nil {
			b.timer.Reset(b.timeout)
		}
		b.mu.Unlock()
	}
	if err != nil {
		b.mu.Lock()
		timedOut := b.timedOut
		if !b.closed && b.timer != nil {
			b.timer.Stop()
		}
		b.mu.Unlock()
		if timedOut {
			return n, fmt.Errorf("%w: upstream stream was idle for %s", ErrStreamIdle, b.timeout)
		}
	}
	return n, err
}

func (b *IdleBody) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	if b.timer != nil {
		b.timer.Stop()
	}
	b.mu.Unlock()
	return b.rc.Close()
}
