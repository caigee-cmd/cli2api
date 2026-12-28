package logs

import (
	"context"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

type timingPersister struct {
	persistOnly
	attempts chan accounts.RequestAttempt
}

func (p *timingPersister) InsertRequestAttempt(_ context.Context, attempt accounts.RequestAttempt) error {
	p.attempts <- attempt
	return nil
}

func TestRecorderPublishesFirstUpstreamStart(t *testing.T) {
	store := &timingPersister{attempts: make(chan accounts.RequestAttempt, 2)}
	recorder := NewRequestRecorder(store)
	defer recorder.Close()

	received := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	recorder.Start(accounts.RequestLog{
		ID:        "req-timing",
		CreatedAt: received,
		Status:    accounts.RequestStatusStarted,
	})
	recorder.Attempt(accounts.RequestAttempt{
		ID:           "attempt-0",
		RequestID:    "req-timing",
		AttemptIndex: 0,
		StartedAt:    received.Add(35 * time.Millisecond),
	})
	recorder.Attempt(accounts.RequestAttempt{
		ID:           "attempt-1",
		RequestID:    "req-timing",
		AttemptIndex: 1,
		StartedAt:    received.Add(90 * time.Millisecond),
	})

	first := <-store.attempts
	if first.UpstreamStartMs == nil || *first.UpstreamStartMs != 35 {
		t.Fatalf("first upstream start = %v, want 35", first.UpstreamStartMs)
	}
	second := <-store.attempts
	if second.UpstreamStartMs != nil {
		t.Fatalf("failover attempt moved the boundary: %v", *second.UpstreamStartMs)
	}
}
