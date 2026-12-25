package logs

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

func waitForRecordedLifecycleState(t *testing.T, store *sqlstore.Store, id string, want string) sqlstore.RequestLifecycle {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(3 * time.Second)
	var last sqlstore.RequestLifecycle
	var lastErr error
	for time.Now().Before(deadline) {
		last, lastErr = store.GetRequestLifecycle(ctx, id)
		if lastErr == nil && last.State == want {
			return last
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("request %s lifecycle did not reach %q: last=%+v err=%v", id, want, last, lastErr)
	return sqlstore.RequestLifecycle{}
}

func TestRequestRecorderStartDurableWritesBeforeReturning(t *testing.T) {
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "durable-start.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	recorder := NewRequestRecorder(store)
	defer recorder.Close()
	started := time.Now().UTC().Add(-time.Second)
	if err := recorder.StartDurable(ctx, accounts.RequestLog{
		ID: "sync_start", CreatedAt: started, Status: accounts.RequestStatusStarted, RequestedModel: "model-a",
	}); err != nil {
		t.Fatalf("StartDurable: %v", err)
	}
	// No polling: the durable Start contract is synchronous.
	row, err := store.GetRequestLifecycle(ctx, "sync_start")
	if err != nil {
		t.Fatalf("GetRequestLifecycle immediately after StartDurable: %v", err)
	}
	if row.State != sqlstore.RequestLifecycleStarted || row.Status != accounts.RequestStatusStarted || row.StateVersion != 1 {
		t.Fatalf("durable start lifecycle = %+v", row)
	}
	// Finish remains monotonic and terminal-priority even though it is queued.
	recorder.Finish(accounts.RequestLog{ID: "sync_start", Status: accounts.RequestStatusOK, RequestedModel: "model-a"})
	terminal := waitForRecordedLifecycleState(t, store, "sync_start", sqlstore.RequestLifecycleTerminal)
	if terminal.StateVersion != 2 || terminal.Status != accounts.RequestStatusOK || terminal.FinishedAt == nil {
		t.Fatalf("terminal lifecycle = %+v", terminal)
	}
}
func TestRequestRecorderUsesDurableLifecycleStore(t *testing.T) {
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "recorder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	recorder := NewRequestRecorder(store)
	if recorder.Store() == nil {
		t.Fatal("real store was not exposed as RequestStore")
	}

	base := time.Now().UTC()
	id := "recorder_lifecycle"
	recorder.Start(accounts.RequestLog{
		ID: id, CreatedAt: base, Status: accounts.RequestStatusStarted, RequestedModel: "model-a",
	})
	waitForRecordedLifecycleState(t, store, id, sqlstore.RequestLifecycleStarted)

	recorder.Finish(accounts.RequestLog{
		ID: id, Status: accounts.RequestStatusStreaming, RequestedModel: "model-a",
	})
	streaming := waitForRecordedLifecycleState(t, store, id, sqlstore.RequestLifecycleStreaming)
	if streaming.StateVersion != 2 || streaming.StreamingAt == nil {
		t.Fatalf("streaming lifecycle = %+v", streaming)
	}

	prompt, completion := 13, 8
	recorder.Finish(accounts.RequestLog{
		ID: id, Status: accounts.RequestStatusOK, RequestedModel: "model-a",
		PromptTokens: &prompt, CompletionTokens: &completion,
	})
	terminal := waitForRecordedLifecycleState(t, store, id, sqlstore.RequestLifecycleTerminal)
	if terminal.Status != accounts.RequestStatusOK || terminal.StateVersion != 3 || terminal.FinishedAt == nil {
		t.Fatalf("terminal lifecycle = %+v", terminal)
	}
	recorder.Close()

	// Store-level terminal priority holds even for a bypassed writer.
	if err := store.FinishRequest(ctx, accounts.RequestLog{ID: id, Status: accounts.RequestStatusError, ErrorCode: "late"}); err != nil {
		t.Fatal(err)
	}
	terminal, err = store.GetRequestLifecycle(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if terminal.Status != accounts.RequestStatusOK || terminal.StateVersion != 3 {
		t.Fatalf("terminal row overwritten after recorder finish: %+v", terminal)
	}
	row, err := store.GetRequestLog(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if row.PromptTokens == nil || *row.PromptTokens != prompt || row.CompletionTokens == nil || *row.CompletionTokens != completion {
		t.Fatalf("terminal usage lost: %+v", row)
	}
}

func TestRequestRecorderFinishBeforeStartAndMaintenanceReconcile(t *testing.T) {
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "reconcile.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	recorder := NewRequestRecorder(store)

	// Finish can win the race against Start: the store UPSERT creates a
	// terminal row instead of leaving an orphaned open request.
	recorder.Finish(accounts.RequestLog{ID: "finish_first", Status: accounts.RequestStatusOK})
	finishFirst := waitForRecordedLifecycleState(t, store, "finish_first", sqlstore.RequestLifecycleTerminal)
	if finishFirst.StateVersion != 1 || finishFirst.FinishedAt == nil {
		t.Fatalf("finish-first lifecycle = %+v", finishFirst)
	}

	// The maintenance loop's periodic reconcile terminalizes a stale open row
	// through the same lifecycle state machine.
	old := time.Now().UTC().Add(-7 * time.Hour)
	if err := store.StartRequest(ctx, accounts.RequestLog{
		ID: "stale_open", CreatedAt: old, Status: accounts.RequestStatusStarted, RequestedModel: "model-a",
	}); err != nil {
		t.Fatal(err)
	}
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "checkin-retention", Provider: "qoder", Region: "global"})
	if err != nil {
		t.Fatal(err)
	}
	oldCheckin := time.Now().UTC().Add(-800 * 24 * time.Hour)
	inWindowCheckin := time.Now().UTC().Add(-700 * 24 * time.Hour)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO checkin_records (id, account_id, status, message, created_at)
VALUES ('maintenance_old_checkin', ?, 'success', 'old', ?), ('maintenance_700d_checkin', ?, 'success', 'kept', ?)`,
		account.ID, oldCheckin.UTC().Format(time.RFC3339Nano), account.ID, inWindowCheckin.UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	recorder.maintenanceOnce()
	stale, err := store.GetRequestLifecycle(ctx, "stale_open")
	if err != nil {
		t.Fatal(err)
	}
	if stale.State != sqlstore.RequestLifecycleTerminal || stale.Status != accounts.RequestStatusError || stale.FinishedAt == nil {
		t.Fatalf("stale open lifecycle = %+v", stale)
	}
	row, err := store.GetRequestLog(ctx, "stale_open")
	if err != nil {
		t.Fatal(err)
	}
	if row.ErrorCode != accounts.RequestErrorCodeGatewayRestart {
		t.Fatalf("stale reconcile error_code = %q", row.ErrorCode)
	}
	var checkins int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM checkin_records WHERE id = 'maintenance_old_checkin'`).Scan(&checkins); err != nil {
		t.Fatal(err)
	}
	if checkins != 0 {
		t.Fatalf("maintenance did not purge old check-in records: %d", checkins)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM checkin_records WHERE id = 'maintenance_700d_checkin'`).Scan(&checkins); err != nil {
		t.Fatal(err)
	}
	if checkins != 1 {
		t.Fatalf("maintenance shortened check-in retention below 730 days: count=%d", checkins)
	}
	recorder.Close()
}

type lifecycleBlockingPersister struct {
	persistOnly
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *lifecycleBlockingPersister) InsertRequestLog(context.Context, accounts.RequestLog) error {
	p.once.Do(func() { close(p.entered) })
	<-p.release
	return nil
}

func TestRequestRecorderCountsAuxiliaryDropsAndFlushTimeout(t *testing.T) {
	recorder := NewRequestRecorder(persistOnly{})
	entered := make(chan struct{})
	release := make(chan struct{})
	recorder.enqueueExtra("block", func(context.Context) error {
		close(entered)
		<-release
		return nil
	})
	<-entered
	for i := 0; i < auxiliaryQueueSize+8; i++ {
		recorder.StreamDiagnostic(accounts.RequestStreamDiagnostic{RequestID: fmt.Sprintf("drop_%d", i)})
	}
	if got := recorder.DroppedAuxiliaryDetails(); got == 0 {
		t.Fatal("auxiliary queue saturation did not increment the drop counter")
	}
	close(release)
	recorder.Close()

	blocker := &lifecycleBlockingPersister{entered: make(chan struct{}), release: make(chan struct{})}
	blocked := NewRequestRecorder(blocker)
	blocked.Start(accounts.RequestLog{ID: "wedged", Status: accounts.RequestStatusStarted})
	<-blocker.entered
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := blocked.CloseContext(ctx); err == nil {
		t.Fatal("CloseContext unexpectedly completed before the blocked store")
	}
	if got := blocked.FlushTimeouts(); got != 1 {
		t.Fatalf("flush timeouts = %d, want 1", got)
	}
	close(blocker.release)
}
