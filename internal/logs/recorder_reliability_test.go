package logs

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/secrets"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

// orderedPersister records every write with its complete payload so a test can
// prove that coalescing did not lose a newer observation.
type orderedPersister struct {
	persistOnly
	mu      sync.Mutex
	starts  map[string]string
	updates []accounts.RequestLog
	attempt []accounts.RequestAttempt
	failN   int32
}

func newOrderedPersister() *orderedPersister {
	return &orderedPersister{starts: map[string]string{}}
}

func (p *orderedPersister) InsertRequestLog(_ context.Context, log accounts.RequestLog) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.starts[log.ID] = log.Status
	return nil
}

func (p *orderedPersister) UpdateRequestLog(_ context.Context, log accounts.RequestLog) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.updates = append(p.updates, log)
	return nil
}

func (p *orderedPersister) InsertRequestAttempt(_ context.Context, attempt accounts.RequestAttempt) error {
	if n := atomic.AddInt32(&p.failN, -1); n >= 0 {
		return errors.New("attempt store unavailable")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attempt = append(p.attempt, attempt)
	return nil
}

func (p *orderedPersister) lastUpdate(id string) (accounts.RequestLog, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := len(p.updates) - 1; i >= 0; i-- {
		if p.updates[i].ID == id {
			return p.updates[i], true
		}
	}
	return accounts.RequestLog{}, false
}

// TestRequestRecorderPersistsEveryUniqueIDUnderSlowStore covers the original
// fixed-256 queue failure: more concurrent requests than the queue capacity
// must all retain Start and terminal state when the writer is slow.
func TestRequestRecorderPersistsEveryUniqueIDUnderSlowStore(t *testing.T) {
	persister := newOrderedPersister()
	recorder := NewRequestRecorder(persister)
	const n = 700
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("slow_%04d", i)
			recorder.Start(accounts.RequestLog{ID: id, Status: accounts.RequestStatusStarted})
			recorder.Finish(accounts.RequestLog{ID: id, Status: accounts.RequestStatusOK})
		}(i)
	}
	wg.Wait()
	recorder.Close()
	if len(persister.starts) != n {
		t.Fatalf("persisted starts = %d, want %d", len(persister.starts), n)
	}
	for id, insertedStatus := range persister.starts {
		if insertedStatus != accounts.RequestStatusOK {
			if last, ok := persister.lastUpdate(id); !ok || last.Status != accounts.RequestStatusOK {
				t.Fatalf("request %s has no terminal state (insert=%q update=%+v)", id, insertedStatus, last)
			}
		}
	}
}

// TestRequestRecorderKeepsUpdateAddedWhileStoreWriteInFlight proves the
// version fence: a streaming update that arrives during the in-flight start
// write must not be acknowledged by that write.
func TestRequestRecorderKeepsUpdateAddedWhileStoreWriteInFlight(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	persister := &gatePersister{entered: entered, release: release}
	recorder := NewRequestRecorder(persister)
	recorder.Start(accounts.RequestLog{ID: "race", Status: accounts.RequestStatusStarted})
	<-entered
	recorder.Finish(accounts.RequestLog{ID: "race", Status: accounts.RequestStatusStreaming, RequestedModel: "v2"})
	close(release)
	recorder.Close()
	last, ok := persister.lastUpdate("race")
	if !ok || last.RequestedModel != "v2" {
		t.Fatalf("last update = %+v, want the in-flight streaming update", last)
	}
}

type gatePersister struct {
	persistOnly
	entered chan struct{}
	release chan struct{}
	mu      sync.Mutex
	updates []accounts.RequestLog
}

func (p *gatePersister) InsertRequestLog(context.Context, accounts.RequestLog) error {
	select {
	case p.entered <- struct{}{}:
	default:
	}
	<-p.release
	return nil
}

func (p *gatePersister) UpdateRequestLog(_ context.Context, log accounts.RequestLog) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.updates = append(p.updates, log)
	return nil
}

func (p *gatePersister) lastUpdate(string) (accounts.RequestLog, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.updates) == 0 {
		return accounts.RequestLog{}, false
	}
	return p.updates[len(p.updates)-1], true
}

// TestRequestRecorderAttemptSurvivesAuxiliarySaturation proves attempts are
// not dropped when the diagnostic/usage queue is full.
func TestRequestRecorderAttemptSurvivesAuxiliarySaturation(t *testing.T) {
	block := make(chan struct{})
	persister := &attemptGatePersister{block: block}
	recorder := NewRequestRecorder(persister)
	for i := 0; i < auxiliaryQueueSize+64; i++ {
		recorder.StreamDiagnostic(accounts.RequestStreamDiagnostic{RequestID: fmt.Sprintf("d%d", i)})
	}
	const attempts = 300
	for i := 0; i < attempts; i++ {
		recorder.Attempt(accounts.RequestAttempt{
			ID: fmt.Sprintf("a%d", i), RequestID: fmt.Sprintf("r%d", i), AttemptIndex: 0,
			Status: accounts.AttemptStatusOK, StartedAt: time.Now().UTC(),
		})
	}
	close(block)
	recorder.Close()
	persister.mu.Lock()
	defer persister.mu.Unlock()
	if len(persister.attempts) != attempts {
		t.Fatalf("persisted attempts = %d, want %d", len(persister.attempts), attempts)
	}
}

type attemptGatePersister struct {
	persistOnly
	block    chan struct{}
	mu       sync.Mutex
	attempts []accounts.RequestAttempt
}

func (p *attemptGatePersister) InsertRequestAttempt(_ context.Context, attempt accounts.RequestAttempt) error {
	<-p.block
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attempts = append(p.attempts, attempt)
	return nil
}

// TestRequestRecorderAttemptRetriesTransientFailure verifies the independent
// attempt channel recovers from a transient store error.
func TestRequestRecorderAttemptRetriesTransientFailure(t *testing.T) {
	persister := newOrderedPersister()
	atomic.StoreInt32(&persister.failN, 2)
	recorder := NewRequestRecorder(persister)
	recorder.Attempt(accounts.RequestAttempt{
		ID: "retry", RequestID: "r1", Status: accounts.AttemptStatusStarted, StartedAt: time.Now().UTC(),
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		persister.mu.Lock()
		n := len(persister.attempt)
		persister.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	recorder.Close()
	persister.mu.Lock()
	defer persister.mu.Unlock()
	if len(persister.attempt) != 1 {
		t.Fatalf("persisted attempts = %d, want 1 after retry", len(persister.attempt))
	}
}

// TestRequestRecorderExposesTerminalPersistenceFailure proves a permanently
// failing store produces a structured diagnostic instead of an invisible
// pending row.
func TestRequestRecorderExposesTerminalPersistenceFailure(t *testing.T) {
	persister := &alwaysFailPersister{}
	recorder := NewRequestRecorder(persister)
	recorder.Start(accounts.RequestLog{ID: "broken", Status: accounts.RequestStatusStarted})
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if len(recorder.PersistFailures()) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	failures := recorder.PersistFailures()
	if len(failures) == 0 || failures[0].ID != "broken" || failures[0].Kind != "request" {
		t.Fatalf("persist failures = %+v, want one request failure for broken", failures)
	}
	if err := recorder.CloseContext(context.Background()); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("CloseContext: %v", err)
	}
}

type alwaysFailPersister struct{ persistOnly }

func (alwaysFailPersister) InsertRequestLog(context.Context, accounts.RequestLog) error {
	return errors.New("disk full")
}

func (alwaysFailPersister) UpdateRequestLog(context.Context, accounts.RequestLog) error {
	return errors.New("disk full")
}

func (alwaysFailPersister) InsertRequestAttempt(context.Context, accounts.RequestAttempt) error {
	return errors.New("disk full")
}

// TestRequestRecorderCloseContextCancelsWedgedStore proves shutdown is bounded
// even when the store ignores its context.
func TestRequestRecorderCloseContextCancelsWedgedStore(t *testing.T) {
	persister := &wedgedPersister{entered: make(chan struct{}, 1), release: make(chan struct{})}
	recorder := NewRequestRecorder(persister)
	recorder.Start(accounts.RequestLog{ID: "wedged", Status: accounts.RequestStatusStarted})
	<-persister.entered
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := recorder.CloseContext(ctx)
	if err == nil {
		t.Fatal("CloseContext must report the deadline that cancelled a wedged store")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("CloseContext took %s, want bounded shutdown", elapsed)
	}
	close(persister.release)
}

type wedgedPersister struct {
	persistOnly
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *wedgedPersister) InsertRequestLog(context.Context, accounts.RequestLog) error {
	p.once.Do(func() { p.entered <- struct{}{} })
	<-p.release
	return nil
}

// TestRequestRecorderTerminalAfterAcknowledgedStart covers the normal
// lifecycle that a 700-request burst test can hide: Start is written and its
// pending entry is cleared before Finish arrives. A later Finish must still
// update the existing row to terminal instead of being treated as a no-op
// insert against an already-present start row.
func TestRequestRecorderTerminalAfterAcknowledgedStart(t *testing.T) {
	persister := newMonotonicPersister()
	recorder := NewRequestRecorder(persister)
	recorder.Start(accounts.RequestLog{ID: "acked", Status: accounts.RequestStatusStarted})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		recorder.pendingMu.Lock()
		n := len(recorder.pending)
		recorder.pendingMu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	recorder.pendingMu.Lock()
	n := len(recorder.pending)
	recorder.pendingMu.Unlock()
	if n != 0 {
		t.Fatalf("start was not acknowledged, pending=%d", n)
	}
	if got := persister.status("acked"); got != accounts.RequestStatusStarted {
		t.Fatalf("after Start status=%q, want started", got)
	}

	recorder.Finish(accounts.RequestLog{ID: "acked", Status: accounts.RequestStatusOK})
	recorder.Close()
	if got := persister.status("acked"); got != accounts.RequestStatusOK {
		t.Fatalf("after Finish status=%q, want ok", got)
	}
}

func TestRequestRecorderCountsPermanentlyDroppedAttempts(t *testing.T) {
	persister := &alwaysFailPersister{}
	recorder := NewRequestRecorder(persister)
	recorder.Attempt(accounts.RequestAttempt{
		ID: "attempt-drop", RequestID: "req-drop", Status: accounts.AttemptStatusStarted, StartedAt: time.Now().UTC(),
	})
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if recorder.DroppedAttempts() > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got := recorder.DroppedAttempts(); got != 1 {
		t.Fatalf("dropped attempts = %d, want 1", got)
	}
	recorder.Close()
}

func TestRequestRecorderCountsQueuedDetailsDroppedByShutdownDeadline(t *testing.T) {
	recorder := NewRequestRecorder(persistOnly{})
	entered := make(chan struct{})
	recorder.enqueueExtra("wait-for-cancel", func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	})
	<-entered
	recorder.StreamDiagnostic(accounts.RequestStreamDiagnostic{RequestID: "queued-at-shutdown"})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := recorder.CloseContext(ctx); err == nil {
		t.Fatal("CloseContext unexpectedly succeeded with a blocked detail task")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if recorder.DroppedAuxiliaryDetails() > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := recorder.DroppedAuxiliaryDetails(); got == 0 {
		t.Fatal("queued detail dropped at shutdown was not counted")
	}
}

type monotonicPersister struct {
	persistOnly
	mu   sync.Mutex
	rows map[string]accounts.RequestLog
}

func newMonotonicPersister() *monotonicPersister {
	return &monotonicPersister{rows: map[string]accounts.RequestLog{}}
}

func (p *monotonicPersister) InsertRequestLogIfAbsent(_ context.Context, log accounts.RequestLog) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.rows[log.ID]; ok {
		return false, nil
	}
	p.rows[log.ID] = log
	return true, nil
}

func (p *monotonicPersister) UpdateRequestLogMonotonic(_ context.Context, log accounts.RequestLog) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.rows[log.ID]; !ok {
		return false, accounts.ErrRequestLogNotFound
	}
	p.rows[log.ID] = log
	return true, nil
}

func (p *monotonicPersister) status(id string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rows[id].Status
}

// TestStartDurableConcurrentFinishOrdersStartBeforeTerminal proves a Finish
// racing with the synchronous durable Start cannot be acknowledged while the
// request_logs row is still absent, and the terminal state wins once written.
func TestStartDurableConcurrentFinishOrdersStartBeforeTerminal(t *testing.T) {
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "durable-race.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	recorder := NewRequestRecorder(store)
	defer recorder.Close()

	const n = 48
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("durable_race_%02d", i)
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if err := recorder.StartDurable(ctx, accounts.RequestLog{
				ID: id, CreatedAt: time.Now().UTC(), Status: accounts.RequestStatusStarted, RequestedModel: "model-a",
			}); err != nil {
				t.Errorf("StartDurable(%s): %v", id, err)
			}
			recorder.Finish(accounts.RequestLog{ID: id, Status: accounts.RequestStatusOK})
		}(id)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("durable_race_%02d", i)
		terminal := waitForRecordedLifecycleState(t, store, id, sqlstore.RequestLifecycleTerminal)
		if terminal.Status != accounts.RequestStatusOK || terminal.FinishedAt == nil {
			t.Fatalf("terminal lifecycle for %s = %+v", id, terminal)
		}
	}
}

type togglePersister struct {
	persistOnly
	mu      sync.Mutex
	fail    bool
	entries map[string]accounts.RequestLog
	writes  int
}

func (p *togglePersister) setFail(fail bool) {
	p.mu.Lock()
	p.fail = fail
	p.mu.Unlock()
}

func (p *togglePersister) failNow() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fail
}

func (p *togglePersister) InsertRequestLog(_ context.Context, log accounts.RequestLog) error {
	if p.failNow() {
		return errors.New("disk full")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.writes++
	if p.entries == nil {
		p.entries = map[string]accounts.RequestLog{}
	}
	if _, ok := p.entries[log.ID]; !ok {
		p.entries[log.ID] = log
	}
	return nil
}

func (p *togglePersister) UpdateRequestLog(_ context.Context, log accounts.RequestLog) error {
	if p.failNow() {
		return errors.New("disk full")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.writes++
	if p.entries == nil {
		p.entries = map[string]accounts.RequestLog{}
	}
	p.entries[log.ID] = log
	return nil
}

func (p *togglePersister) get(id string) (accounts.RequestLog, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	log, ok := p.entries[id]
	return log, ok
}

// TestTerminalFinishRetainedInBacklogAndRecovered proves a permanent store
// failure neither silently drops the terminal Finish nor spins forever, and
// the retained terminal state is persisted once the store recovers.
func TestTerminalFinishRetainedInBacklogAndRecovered(t *testing.T) {
	persister := &togglePersister{fail: true}
	recorder := NewRequestRecorder(persister)
	recorder.Finish(accounts.RequestLog{ID: "backlog_terminal", Status: accounts.RequestStatusOK})

	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if len(recorder.PersistFailures()) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	failures := recorder.PersistFailures()
	if len(failures) == 0 || failures[0].ID != "backlog_terminal" || failures[0].Kind != "request" {
		t.Fatalf("persist failures = %+v, want structured failure for backlog_terminal", failures)
	}
	recorder.pendingMu.Lock()
	backlog := len(recorder.retryBacklog)
	recorder.pendingMu.Unlock()
	if backlog != 1 {
		t.Fatalf("retry backlog = %d, want 1 retained terminal state", backlog)
	}
	// With the store still failing, bounded Close must complete promptly and
	// the terminal state must remain in the durable retry backlog.
	closeStart := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_ = recorder.CloseContext(ctx)
	if elapsed := time.Since(closeStart); elapsed > 2*time.Second {
		t.Fatalf("bounded CloseContext took %s", elapsed)
	}
	recorder.pendingMu.Lock()
	backlog = len(recorder.retryBacklog)
	recorder.pendingMu.Unlock()
	if backlog != 1 {
		t.Fatalf("retry backlog after bounded Close = %d, want 1", backlog)
	}
	// Recovery: maintenance retry and a later Close drain the retained terminal.
	persister.setFail(false)
	recorder.retryBacklogOnce()
	recorder.Close()
	row, ok := persister.get("backlog_terminal")
	if !ok || row.Status != accounts.RequestStatusOK || row.FinishedAt == nil {
		t.Fatalf("terminal Finish not recovered from backlog: %+v ok=%v", row, ok)
	}
}

// TestConcurrentCloseAndFinishBoundedAndNoSilentLoss proves Finish racing
// with Close either persists or remains in the structured retry backlog,
// while Close stays bounded against a permanently failing store.
func TestConcurrentCloseAndFinishBoundedAndNoSilentLoss(t *testing.T) {
	persister := &togglePersister{fail: true}
	recorder := NewRequestRecorder(persister)
	const n = 32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("close_race_%02d", i)
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			<-start
			recorder.Finish(accounts.RequestLog{ID: id, Status: accounts.RequestStatusOK})
		}(id)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		recorder.Close()
	}()
	close(start)
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("concurrent Close/Finish did not complete within bounded time")
	}
	persister.setFail(false)
	recorder.retryBacklogOnce()
	recorder.Close()
	persister.mu.Lock()
	defer persister.mu.Unlock()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("close_race_%02d", i)
		row, ok := persister.entries[id]
		if !ok || row.Status != accounts.RequestStatusOK || row.FinishedAt == nil {
			t.Fatalf("terminal Finish for %s missing after recovery: %+v ok=%v backlog=%d failures=%+v",
				id, row, ok, len(recorder.retryBacklog), recorder.PersistFailures())
		}
	}
}

// TestProductionMaintenancePrunesResponseStatesAndStateEvents pins the
// production MaintenanceLoop contract: response-state expiry, state-event
// pruning, check-in retention, and stale-open reconciliation all run from
// the same loop that app.go starts.
func TestProductionMaintenancePrunesResponseStatesAndStateEvents(t *testing.T) {
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "maintenance.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	master := make([]byte, 32)
	for i := range master {
		master[i] = 1
	}
	ring, err := secrets.New("active-1", master, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ConfigureResponseState(ring, sqlstore.ResponseStateLimits{
		MaxEntries: 16, MaxBytes: 4096, TTL: time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutResponseState(ctx, sqlstore.ResponseState{
		APIKeyID: "key", SessionID: "session", ResponseID: "expired", Payload: []byte("secret"),
		ExpiresAt: time.Now().UTC().Add(-time.Minute),
	}); !errors.Is(err, sqlstore.ErrResponseStateExpired) {
		// PutResponseState rejects already-expired states; seed an expired row
		// directly so maintenance has a real row to reclaim.
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO response_states (api_key_id, session_id, response_id, ciphertext, size_bytes, created_at, updated_at, expires_at)
VALUES ('key', 'session', 'expired', x'00', 1, ?, ?, ?)`,
			formatMaintenanceTime(time.Now().UTC().Add(-2*time.Hour)),
			formatMaintenanceTime(time.Now().UTC().Add(-2*time.Hour)),
			formatMaintenanceTime(time.Now().UTC().Add(-time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.PutResponseState(ctx, sqlstore.ResponseState{
		APIKeyID: "key", SessionID: "session", ResponseID: "live", Payload: []byte("keep"),
	}); err != nil {
		t.Fatal(err)
	}

	oldEvent := time.Now().UTC().Add(-time.Duration(sqlstore.DefaultCheckinRetentionDays+2) * 24 * time.Hour)
	if _, err := store.AppendStateEvent(ctx, sqlstore.StateEvent{
		Scope: "account", EntityID: "acc-1", StateVersion: 1, ObservedAt: oldEvent, EventType: "old",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendStateEvent(ctx, sqlstore.StateEvent{
		Scope: "account", EntityID: "acc-1", StateVersion: 2, ObservedAt: time.Now().UTC(), EventType: "latest",
	}); err != nil {
		t.Fatal(err)
	}
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "maintenance-checkin", Provider: "qoder", Region: "global"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO checkin_records (id, account_id, status, message, created_at)
VALUES ('maintenance_old', ?, 'success', 'old', ?)`,
		account.ID, formatMaintenanceTime(oldEvent)); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	recorder := NewRequestRecorder(store)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		recorder.MaintenanceLoop(stop, time.Hour)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var expiredStates, oldEvents, oldCheckins int
		if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM response_states WHERE expires_at <= ?`,
			formatMaintenanceTime(time.Now().UTC())).Scan(&expiredStates); err != nil {
			t.Fatal(err)
		}
		if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM state_events WHERE event_type = 'old'`).Scan(&oldEvents); err != nil {
			t.Fatal(err)
		}
		if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM checkin_records WHERE id = 'maintenance_old'`).Scan(&oldCheckins); err != nil {
			t.Fatal(err)
		}
		if expiredStates == 0 && oldEvents == 0 && oldCheckins == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	recorder.Close()

	var count int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM response_states WHERE response_id = 'expired'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expired response state not purged: count=%d err=%v", count, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM response_states WHERE response_id = 'live'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("live response state lost: count=%d err=%v", count, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM state_events WHERE event_type = 'old'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("old state event not pruned: count=%d err=%v", count, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM state_events WHERE event_type = 'latest'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("latest state event fence lost: count=%d err=%v", count, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM checkin_records WHERE id = 'maintenance_old'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("old check-in record not purged: count=%d err=%v", count, err)
	}
}

func formatMaintenanceTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}
