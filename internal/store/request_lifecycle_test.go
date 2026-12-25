package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func openLifecycleTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := OpenStore(filepath.Join(t.TempDir(), "lifecycle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestRequestLifecycleForwardOnlyAndIdempotentFinish(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	id := "req_lifecycle"

	if err := store.StartRequest(ctx, accounts.RequestLog{
		ID: id, CreatedAt: base, Status: accounts.RequestStatusStarted, RequestedModel: "model-a",
	}); err != nil {
		t.Fatal(err)
	}
	lifecycle, err := store.GetRequestLifecycle(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if lifecycle.State != RequestLifecycleStarted || lifecycle.StateVersion != 1 || lifecycle.Status != accounts.RequestStatusStarted {
		t.Fatalf("after start lifecycle = %+v", lifecycle)
	}
	if lifecycle.AttemptingAt != nil || lifecycle.StreamingAt != nil || lifecycle.FinishedAt != nil {
		t.Fatalf("start timestamps should be empty: %+v", lifecycle)
	}

	// Start is idempotent and cannot rewrite the original minimal row.
	if err := store.StartRequest(ctx, accounts.RequestLog{
		ID: id, CreatedAt: base.Add(time.Minute), Status: accounts.RequestStatusStarted, RequestedModel: "model-b",
	}); err != nil {
		t.Fatal(err)
	}
	log, err := store.GetRequestLog(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if log.RequestedModel != "model-a" {
		t.Fatalf("duplicate start rewrote model: %q", log.RequestedModel)
	}

	attemptAt := base.Add(2 * time.Second)
	if err := store.TransitionRequest(ctx, id, RequestLifecycleAttempting, attemptAt); err != nil {
		t.Fatal(err)
	}
	lifecycle, _ = store.GetRequestLifecycle(ctx, id)
	if lifecycle.State != RequestLifecycleAttempting || lifecycle.StateVersion != 2 || lifecycle.Status != RequestStatusAttempting {
		t.Fatalf("after attempting lifecycle = %+v", lifecycle)
	}
	if lifecycle.AttemptingAt == nil || !lifecycle.AttemptingAt.Equal(attemptAt) {
		t.Fatalf("attempting_at = %v, want %s", lifecycle.AttemptingAt, attemptAt)
	}

	// Backward and duplicate transitions are no-ops.
	if err := store.TransitionRequest(ctx, id, RequestLifecycleStarted, attemptAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := store.TransitionRequest(ctx, id, RequestLifecycleAttempting, attemptAt.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	lifecycle, _ = store.GetRequestLifecycle(ctx, id)
	if lifecycle.State != RequestLifecycleAttempting || lifecycle.StateVersion != 2 {
		t.Fatalf("backward transition changed lifecycle: %+v", lifecycle)
	}

	streamAt := base.Add(4 * time.Second)
	if err := store.TransitionRequest(ctx, id, RequestLifecycleStreaming, streamAt); err != nil {
		t.Fatal(err)
	}
	lifecycle, _ = store.GetRequestLifecycle(ctx, id)
	if lifecycle.State != RequestLifecycleStreaming || lifecycle.StateVersion != 3 || lifecycle.Status != accounts.RequestStatusStreaming {
		t.Fatalf("after streaming lifecycle = %+v", lifecycle)
	}
	if lifecycle.StreamingAt == nil || !lifecycle.StreamingAt.Equal(streamAt) {
		t.Fatalf("streaming_at = %v, want %s", lifecycle.StreamingAt, streamAt)
	}

	finishAt := base.Add(5 * time.Second)
	prompt, completion := 11, 7
	if err := store.FinishRequest(ctx, accounts.RequestLog{
		ID: id, Status: accounts.RequestStatusOK, FinishedAt: &finishAt,
		RequestedModel: "model-a", PromptTokens: &prompt, CompletionTokens: &completion,
	}); err != nil {
		t.Fatal(err)
	}
	lifecycle, _ = store.GetRequestLifecycle(ctx, id)
	if lifecycle.State != RequestLifecycleTerminal || lifecycle.StateVersion != 4 || lifecycle.Status != accounts.RequestStatusOK {
		t.Fatalf("after finish lifecycle = %+v", lifecycle)
	}
	if lifecycle.FinishedAt == nil || !lifecycle.FinishedAt.Equal(finishAt) {
		t.Fatalf("finished_at = %v, want %s", lifecycle.FinishedAt, finishAt)
	}
	if lifecycle.AttemptingAt == nil || !lifecycle.AttemptingAt.Equal(attemptAt) ||
		lifecycle.StreamingAt == nil || !lifecycle.StreamingAt.Equal(streamAt) {
		t.Fatalf("terminal projection lost earlier transition timestamps: %+v", lifecycle)
	}

	// Terminal priority: a later error/streaming finish cannot overwrite the
	// first terminal result or its usage.
	later := finishAt.Add(time.Second)
	otherPrompt := 99
	if err := store.FinishRequest(ctx, accounts.RequestLog{
		ID: id, Status: accounts.RequestStatusError, FinishedAt: &later,
		ErrorCode: "late", PromptTokens: &otherPrompt,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateRequestLog(ctx, accounts.RequestLog{
		ID: id, Status: accounts.RequestStatusStreaming, FinishedAt: &later,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertRequestLog(ctx, accounts.RequestLog{
		ID: id, Status: accounts.RequestStatusCanceled, FinishedAt: &later,
	}); err != nil {
		t.Fatal(err)
	}
	lifecycle, _ = store.GetRequestLifecycle(ctx, id)
	if lifecycle.State != RequestLifecycleTerminal || lifecycle.Status != accounts.RequestStatusOK || lifecycle.StateVersion != 4 {
		t.Fatalf("terminal was overwritten: %+v", lifecycle)
	}
	log, err = store.GetRequestLog(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if log.Status != accounts.RequestStatusOK || log.ErrorCode != "" || log.PromptTokens == nil || *log.PromptTokens != prompt {
		t.Fatalf("terminal row fields changed: %+v", log)
	}
}

func TestFinishRequestUpsertsBeforeStartAndGuardsErrors(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	finishAt := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)

	// Finish-before-Start is a real UPSERT, not a missing-row error.
	if err := store.FinishRequest(ctx, accounts.RequestLog{
		ID: "finish_first", Status: accounts.RequestStatusError, FinishedAt: &finishAt,
		ErrorCode: "boom",
	}); err != nil {
		t.Fatal(err)
	}
	lifecycle, err := store.GetRequestLifecycle(ctx, "finish_first")
	if err != nil {
		t.Fatal(err)
	}
	if lifecycle.State != RequestLifecycleTerminal || lifecycle.Status != accounts.RequestStatusError || lifecycle.StateVersion != 1 {
		t.Fatalf("finish-first lifecycle = %+v", lifecycle)
	}
	if lifecycle.FinishedAt == nil || !lifecycle.FinishedAt.Equal(finishAt) {
		t.Fatalf("finish-first finished_at = %v", lifecycle.FinishedAt)
	}
	if lifecycle.AttemptingAt == nil || lifecycle.StreamingAt == nil {
		t.Fatalf("finish-first did not seed historical timestamps: %+v", lifecycle)
	}
	// A later Start cannot resurrect the terminal row.
	if err := store.StartRequest(ctx, accounts.RequestLog{ID: "finish_first", Status: accounts.RequestStatusStarted}); err != nil {
		t.Fatal(err)
	}
	lifecycle, _ = store.GetRequestLifecycle(ctx, "finish_first")
	if lifecycle.State != RequestLifecycleTerminal || lifecycle.Status != accounts.RequestStatusError {
		t.Fatalf("start resurrected terminal row: %+v", lifecycle)
	}

	if err := store.UpdateRequestLog(ctx, accounts.RequestLog{ID: "update_first", Status: accounts.RequestStatusOK}); err != nil {
		t.Fatalf("UpdateRequestLog missing-row UPSERT: %v", err)
	}
	updatedFirst, err := store.GetRequestLifecycle(ctx, "update_first")
	if err != nil || updatedFirst.State != RequestLifecycleTerminal || updatedFirst.Status != accounts.RequestStatusOK {
		t.Fatalf("update_first lifecycle = %+v err=%v", updatedFirst, err)
	}

	if err := store.TransitionRequest(ctx, "missing", RequestLifecycleAttempting, finishAt); !errors.Is(err, accounts.ErrRequestLogNotFound) {
		t.Fatalf("transition missing error = %v", err)
	}
	if err := store.TransitionRequest(ctx, "finish_first", RequestLifecycleTerminal, finishAt); !errors.Is(err, ErrRequestLifecycleTerminalRequiresFinish) {
		t.Fatalf("terminal transition error = %v", err)
	}
	if err := store.TransitionRequest(ctx, "finish_first", "bogus", finishAt); !errors.Is(err, ErrInvalidRequestLifecycleState) {
		t.Fatalf("invalid transition error = %v", err)
	}
}

func TestRequestLifecycleMonotonicUpdateReconcileAndExpire(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	old := now.Add(-2 * time.Hour)

	if err := store.StartRequest(ctx, accounts.RequestLog{
		ID: "monotonic", CreatedAt: now.Add(-time.Minute), Status: accounts.RequestStatusStarted,
	}); err != nil {
		t.Fatal(err)
	}
	changed, err := store.UpdateRequestLogMonotonic(ctx, accounts.RequestLog{
		ID: "monotonic", Status: accounts.RequestStatusStreaming, RequestedModel: "streamed",
	})
	if err != nil || !changed {
		t.Fatalf("streaming update changed=%v err=%v", changed, err)
	}
	changed, err = store.UpdateRequestLogMonotonic(ctx, accounts.RequestLog{
		ID: "monotonic", Status: accounts.RequestStatusStarted, RequestedModel: "regressed",
	})
	if err != nil || changed {
		t.Fatalf("backward update changed=%v err=%v", changed, err)
	}
	lifecycle, _ := store.GetRequestLifecycle(ctx, "monotonic")
	if lifecycle.State != RequestLifecycleStreaming || lifecycle.StateVersion != 2 {
		t.Fatalf("monotonic lifecycle = %+v", lifecycle)
	}
	if _, err := store.UpdateRequestLogMonotonic(ctx, accounts.RequestLog{ID: "absent", Status: accounts.RequestStatusOK}); !errors.Is(err, accounts.ErrRequestLogNotFound) {
		t.Fatalf("missing monotonic update error = %v", err)
	}

	// Seed one row per lifecycle state for stale reconciliation.
	for id, status := range map[string]string{
		"reconcile_started":   accounts.RequestStatusStarted,
		"reconcile_attempt":   RequestStatusAttempting,
		"reconcile_streaming": accounts.RequestStatusStreaming,
		"reconcile_terminal":  accounts.RequestStatusOK,
		"reconcile_fresh":     accounts.RequestStatusStarted,
	} {
		created := old
		if id == "reconcile_fresh" {
			created = now.Add(-time.Minute)
		}
		if err := store.StartRequest(ctx, accounts.RequestLog{ID: id, CreatedAt: created, Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	reconciled, err := store.ReconcileStaleRequestLogs(ctx, now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if reconciled != 3 {
		t.Fatalf("reconciled = %d, want 3", reconciled)
	}
	for _, id := range []string{"reconcile_started", "reconcile_attempt", "reconcile_streaming"} {
		lifecycle, err := store.GetRequestLifecycle(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if lifecycle.State != RequestLifecycleTerminal || lifecycle.Status != accounts.RequestStatusError || lifecycle.FinishedAt == nil {
			t.Fatalf("%s was not terminalized: %+v", id, lifecycle)
		}
		if lifecycle.StateVersion != 2 {
			t.Fatalf("%s version = %d, want 2", id, lifecycle.StateVersion)
		}
	}
	fresh, _ := store.GetRequestLifecycle(ctx, "reconcile_fresh")
	if fresh.State != RequestLifecycleStarted || fresh.StateVersion != 1 {
		t.Fatalf("fresh row reconciled: %+v", fresh)
	}

	// Detail expiry terminalizes an attempting row before blanking detail and
	// never clears finished_at.
	expireOld := time.Now().UTC().Add(-2 * time.Hour)
	if err := store.StartRequest(ctx, accounts.RequestLog{
		ID: "expire_attempt", CreatedAt: expireOld, Status: accounts.RequestStatusStarted,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.TransitionRequest(ctx, "expire_attempt", RequestLifecycleAttempting, expireOld.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	expired, err := store.ExpireRequestLogDetail(ctx, time.Hour)
	if err != nil || expired < 1 {
		t.Fatalf("expire = %d err=%v", expired, err)
	}
	lifecycle, err = store.GetRequestLifecycle(ctx, "expire_attempt")
	if err != nil {
		t.Fatal(err)
	}
	if lifecycle.State != RequestLifecycleTerminal || lifecycle.FinishedAt == nil {
		t.Fatalf("expired attempting row = %+v", lifecycle)
	}
	log, err := store.GetRequestLog(ctx, "expire_attempt")
	if err != nil {
		t.Fatal(err)
	}
	if !log.DetailExpired || log.FinishedAt == nil || log.Status != accounts.RequestStatusError {
		t.Fatalf("expired row = %+v", log)
	}
}

func TestRequestLifecycleValidationAndZeroFinishedTimestamp(t *testing.T) {
	if !IsValidRequestLifecycleTransition(RequestLifecycleStarted, RequestLifecycleAttempting) {
		t.Fatal("started -> attempting should be valid")
	}
	for _, pair := range [][2]string{
		{RequestLifecycleStreaming, RequestLifecycleStarted},
		{"bogus", RequestLifecycleAttempting},
		{RequestLifecycleStarted, "bogus"},
		{RequestLifecycleTerminal, RequestLifecycleAttempting},
	} {
		if IsValidRequestLifecycleTransition(pair[0], pair[1]) {
			t.Fatalf("transition %q -> %q unexpectedly valid", pair[0], pair[1])
		}
	}

	ctx := context.Background()
	store := openLifecycleTestStore(t)
	zero := time.Time{}
	if err := store.FinishRequest(ctx, accounts.RequestLog{
		ID: "zero-finished", Status: accounts.RequestStatusOK, FinishedAt: &zero,
	}); err != nil {
		t.Fatal(err)
	}
	lifecycle, err := store.GetRequestLifecycle(ctx, "zero-finished")
	if err != nil || lifecycle.FinishedAt == nil || lifecycle.FinishedAt.IsZero() {
		t.Fatalf("zero finished_at was not replaced: lifecycle=%+v err=%v", lifecycle, err)
	}
	if err := store.InsertRequestLog(ctx, accounts.RequestLog{
		ID: "insert-terminal", Status: accounts.RequestStatusError,
	}); err != nil {
		t.Fatal(err)
	}
	lifecycle, err = store.GetRequestLifecycle(ctx, "insert-terminal")
	if err != nil || lifecycle.State != RequestLifecycleTerminal || lifecycle.FinishedAt == nil {
		t.Fatalf("terminal insert missing finish timestamp: lifecycle=%+v err=%v", lifecycle, err)
	}
}

func TestReconcileAndDetailExpiryPreserveExistingFinishedAt(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	now := time.Now().UTC()
	existingFinish := now.Add(-30 * time.Minute)

	if err := store.StartRequest(ctx, accounts.RequestLog{
		ID: "reconcile_with_finish", CreatedAt: now.Add(-2 * time.Hour), Status: accounts.RequestStatusStarted,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx,
		`UPDATE request_logs SET finished_at = ? WHERE id = 'reconcile_with_finish'`, formatTime(existingFinish)); err != nil {
		t.Fatal(err)
	}
	reconciled, err := store.ReconcileStaleRequestLogs(ctx, now, time.Hour)
	if err != nil || reconciled != 1 {
		t.Fatalf("reconcile = %d err=%v, want 1", reconciled, err)
	}
	row, err := store.GetRequestLifecycle(ctx, "reconcile_with_finish")
	if err != nil || row.State != RequestLifecycleTerminal || row.FinishedAt == nil || !row.FinishedAt.Equal(existingFinish) {
		t.Fatalf("reconciled row did not preserve finished_at: %+v err=%v", row, err)
	}
	if err := store.StartRequest(ctx, accounts.RequestLog{
		ID: "expire_with_finish", CreatedAt: now.Add(-2 * time.Hour), Status: accounts.RequestStatusStarted,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx,
		`UPDATE request_logs SET finished_at = ? WHERE id = 'expire_with_finish'`, formatTime(existingFinish)); err != nil {
		t.Fatal(err)
	}
	expired, err := store.ExpireRequestLogDetail(ctx, time.Hour)
	if err != nil || expired < 1 {
		t.Fatalf("expire = %d err=%v", expired, err)
	}
	row, err = store.GetRequestLifecycle(ctx, "expire_with_finish")
	if err != nil || row.State != RequestLifecycleTerminal || row.FinishedAt == nil || !row.FinishedAt.Equal(existingFinish) {
		t.Fatalf("expired row did not preserve finished_at: %+v err=%v", row, err)
	}
}
