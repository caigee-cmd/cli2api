package logs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

type orderPersister struct {
	mu        sync.Mutex
	events    []string
	insertErr error
}

func (p *orderPersister) add(event string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, event)
}

func (p *orderPersister) InsertRequestLog(context.Context, accounts.RequestLog) error {
	p.add("log")
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.insertErr
}
func (p *orderPersister) UpdateRequestLog(context.Context, accounts.RequestLog) error {
	p.add("update")
	return nil
}
func (p *orderPersister) InsertRequestAttempt(_ context.Context, attempt accounts.RequestAttempt) error {
	p.add("attempt:" + attempt.ID)
	return nil
}
func (p *orderPersister) InsertRequestStreamDiagnostic(context.Context, accounts.RequestStreamDiagnostic) error {
	return nil
}
func (p *orderPersister) InsertRequestUsageDetail(context.Context, accounts.RequestUsageDetail) error {
	return nil
}
func (p *orderPersister) PurgeRequestLogs(context.Context, time.Duration, int) (int64, error) {
	return 0, nil
}
func (p *orderPersister) ExpireRequestLogDetail(context.Context, time.Duration) (int64, error) {
	return 0, nil
}

// An attempt from an aggregation classifier can be recorded before Prepare
// starts the parent log. It must wait for the parent row instead of failing
// the request_attempts foreign key.
func TestAttemptBeforeStartWaitsForParentLog(t *testing.T) {
	p := &orderPersister{}
	recorder := NewRequestRecorder(p)
	recorder.Attempt(accounts.RequestAttempt{
		ID: "att-1", RequestID: "req-1", AttemptIndex: 0, Status: accounts.AttemptStatusOK, StartedAt: time.Now(),
	})
	recorder.Start(accounts.RequestLog{ID: "req-1", CreatedAt: time.Now(), Status: accounts.RequestStatusStarted})
	recorder.Close()

	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.events) != 2 || p.events[0] != "log" || p.events[1] != "attempt:att-1" {
		t.Fatalf("events = %v", p.events)
	}
}

// A completed request id must not stay in memory forever. Finish cannot delete
// it (the stream may still write its last attempt), so expiry is the fallback.
func TestAttemptBufferExpiresCompletedRequestIDs(t *testing.T) {
	old := attemptBufferTTL
	attemptBufferTTL = 20 * time.Millisecond
	defer func() { attemptBufferTTL = old }()

	recorder := NewRequestRecorder(&orderPersister{})
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("req-%d", i)
		recorder.Start(accounts.RequestLog{ID: id, CreatedAt: time.Now(), Status: accounts.RequestStatusStarted})
		recorder.Finish(accounts.RequestLog{ID: id, CreatedAt: time.Now(), Status: accounts.RequestStatusOK})
	}
	recorder.Close()
	time.Sleep(2 * attemptBufferTTL)
	if got := recorder.attemptBufferSize(); got != 0 {
		t.Fatalf("retained %d completed request ids after expiry", got)
	}
}

// A classifier attempt dispatched to a request whose Prepare never starts has
// no parent row and no Finish. It must be dropped on expiry, and a failed
// parent insert must drop it immediately because the foreign key can never be
// satisfied.
func TestAttemptBufferDropsPendingWhenParentNeverStarts(t *testing.T) {
	old := attemptBufferTTL
	attemptBufferTTL = 20 * time.Millisecond
	defer func() { attemptBufferTTL = old }()

	p := &orderPersister{insertErr: errors.New("insert failed")}
	recorder := NewRequestRecorder(p)
	recorder.Attempt(accounts.RequestAttempt{ID: "att-orphan", RequestID: "req-orphan", Status: accounts.AttemptStatusOK, StartedAt: time.Now()})
	recorder.Start(accounts.RequestLog{ID: "req-orphan", CreatedAt: time.Now(), Status: accounts.RequestStatusStarted})
	recorder.Close()
	time.Sleep(2 * attemptBufferTTL)
	if got := recorder.attemptBufferSize(); got != 0 {
		t.Fatalf("retained %d pending attempts after failed parent insert", got)
	}
}

// The stream path can write its main log before the final attempt. That
// attempt must still be inserted after Finish, not dropped with the parent id.
func TestAttemptAfterFinishStillInserts(t *testing.T) {
	p := &orderPersister{}
	recorder := NewRequestRecorder(p)
	recorder.Start(accounts.RequestLog{ID: "req-late", CreatedAt: time.Now(), Status: accounts.RequestStatusStarted})
	recorder.Finish(accounts.RequestLog{ID: "req-late", CreatedAt: time.Now(), Status: accounts.RequestStatusOK})
	recorder.Attempt(accounts.RequestAttempt{ID: "att-late", RequestID: "req-late", Status: accounts.AttemptStatusOK, StartedAt: time.Now()})
	recorder.Finalize("req-late")
	recorder.Close()

	p.mu.Lock()
	defer p.mu.Unlock()
	found := false
	for _, event := range p.events {
		if event == "attempt:att-late" {
			found = true
		}
	}
	if !found {
		t.Fatalf("late attempt not inserted: %v", p.events)
	}
}

func TestFinalizeReleasesCompletedRequestID(t *testing.T) {
	recorder := NewRequestRecorder(&orderPersister{})
	recorder.Start(accounts.RequestLog{ID: "req-final", CreatedAt: time.Now(), Status: accounts.RequestStatusStarted})
	recorder.Finish(accounts.RequestLog{ID: "req-final", CreatedAt: time.Now(), Status: accounts.RequestStatusOK})
	recorder.Finalize("req-final")
	recorder.Close()
	if got := recorder.attemptBufferSize(); got != 0 {
		t.Fatalf("Finalize retained %d request ids", got)
	}
}
