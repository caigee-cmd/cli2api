// Package reqtiming carries request-local latency milestones without changing
// the routing or logging contracts. A pointer is shared between gateway,
// executor, and recorder so the first upstream attempt can be observed after
// the request log has already been created.
package reqtiming

import (
	"context"
	"sync"
	"time"
)

type contextKey struct{}

// Sample is safe for the gateway goroutine and provider attempts to update and
// read concurrently.
type Sample struct {
	mu       sync.Mutex
	received time.Time
	parsed   time.Time
}

func New(received time.Time) *Sample {
	if received.IsZero() {
		received = time.Now().UTC()
	}
	return &Sample{received: received.UTC()}
}

func With(ctx context.Context, sample *Sample) context.Context {
	if sample == nil {
		return ctx
	}
	return context.WithValue(ctx, contextKey{}, sample)
}

func FromContext(ctx context.Context) *Sample {
	if ctx == nil {
		return nil
	}
	sample, _ := ctx.Value(contextKey{}).(*Sample)
	return sample
}

func (s *Sample) MarkParsed(at time.Time) {
	if s == nil || at.IsZero() {
		return
	}
	s.mu.Lock()
	if s.parsed.IsZero() {
		s.parsed = at.UTC()
	}
	s.mu.Unlock()
}

func (s *Sample) ReceivedAt() time.Time {
	if s == nil {
		return time.Time{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.received
}

func (s *Sample) ParseMilliseconds() *int {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return elapsedMilliseconds(s.received, s.parsed)
}

func elapsedMilliseconds(start, end time.Time) *int {
	if start.IsZero() || end.IsZero() || end.Before(start) {
		return nil
	}
	value := int(end.Sub(start).Milliseconds())
	return &value
}
