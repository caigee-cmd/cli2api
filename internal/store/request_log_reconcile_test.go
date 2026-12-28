package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestReconcileOpenRequestLogsMarksOnlyOrphanedDetailRows(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Date(2026, 12, 19, 14, 23, 27, 0, time.UTC)
	prompt := 42
	seed := func(id string, at time.Time, status string, finished *time.Time) {
		t.Helper()
		if err := store.InsertRequestLog(ctx, accounts.RequestLog{
			ID: id, CreatedAt: at, FinishedAt: finished, Stream: true, Status: status,
			RequestedModel: "deepseek-v4.1-flash", PromptTokens: &prompt, AttemptCount: 2,
		}); err != nil {
			t.Fatal(err)
		}
	}

	seed("req_streaming", now.Add(-10*time.Minute), accounts.RequestStatusStreaming, nil)
	seed("req_started", now.Add(-5*time.Minute), accounts.RequestStatusStarted, nil)
	finishedOK := now.Add(-4 * time.Minute)
	seed("req_finished_ok", now.Add(-8*time.Minute), accounts.RequestStatusOK, &finishedOK)
	finishedErr := now.Add(-3 * time.Minute)
	if err := store.InsertRequestLog(ctx, accounts.RequestLog{
		ID: "req_finished_error", CreatedAt: now.Add(-7 * time.Minute), FinishedAt: &finishedErr,
		Stream: true, Status: accounts.RequestStatusError, RequestedModel: "deepseek-v4.1-flash",
		ErrorKind: accounts.KindRateLimit, ErrorCode: "4011", ErrorMessage: "rate limited", AttemptCount: 1,
	}); err != nil {
		t.Fatal(err)
	}
	// A legacy detail-expired terminal row may lack finished_at, but new
	// inserts always persist a terminal timestamp. An in-flight status is
	// still reconciled even when its detail was previously expired.
	seed("req_expired_open", now.Add(-20*24*time.Hour), accounts.RequestStatusStreaming, nil)
	seed("req_expired_ok", now.Add(-20*24*time.Hour), accounts.RequestStatusOK, nil)
	if _, err := store.DB().ExecContext(ctx,
		`UPDATE request_logs SET detail_expired = 1 WHERE id IN (?, ?)`, "req_expired_open", "req_expired_ok"); err != nil {
		t.Fatal(err)
	}

	// Child detail rows on an orphaned request must survive reconciliation.
	if err := store.InsertRequestAttempt(ctx, accounts.RequestAttempt{
		ID: accounts.NewAttemptID(), RequestID: "req_streaming", AttemptIndex: 0, AccountID: "acc_a",
		StartedAt: now.Add(-10 * time.Minute), FinishedAt: &now, Status: accounts.AttemptStatusOK,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertRequestStreamDiagnostic(ctx, accounts.RequestStreamDiagnostic{
		RequestID: "req_streaming", CreatedAt: now.Add(-10 * time.Minute), FinishedAt: &now, SSEEventCount: 3,
	}); err != nil {
		t.Fatal(err)
	}
	credit := 0.5
	if err := store.InsertRequestUsageDetail(ctx, accounts.RequestUsageDetail{
		RequestID: "req_streaming", CreatedAt: now.Add(-10 * time.Minute), Provider: "trae", Credit: &credit, Unit: "credits",
	}); err != nil {
		t.Fatal(err)
	}

	reconciled, err := store.ReconcileOpenRequestLogs(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if reconciled != 3 {
		t.Fatalf("reconciled = %d, want 3 (streaming + started + corrupt expired open)", reconciled)
	}

	for _, id := range []string{"req_streaming", "req_started"} {
		row, err := store.GetRequestLog(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if row.Status != accounts.RequestStatusError ||
			row.ErrorKind != accounts.KindUnavailable ||
			row.ErrorCode != accounts.RequestErrorCodeGatewayRestart ||
			row.ErrorMessage != accounts.RequestErrorMessageGatewayRestart {
			t.Fatalf("%s terminal fields = status:%q kind:%q code:%q msg:%q",
				id, row.Status, row.ErrorKind, row.ErrorCode, row.ErrorMessage)
		}
		if row.FinishedAt == nil || !row.FinishedAt.Equal(now) {
			t.Fatalf("%s finished_at = %v, want %s", id, row.FinishedAt, now)
		}
		if row.PromptTokens == nil || *row.PromptTokens != prompt || row.AttemptCount != 2 {
			t.Fatalf("%s aggregates changed: tokens=%v attempts=%d", id, row.PromptTokens, row.AttemptCount)
		}
	}
	streaming, err := store.GetRequestLog(ctx, "req_streaming")
	if err != nil {
		t.Fatal(err)
	}
	if len(streaming.Attempts) != 1 || streaming.StreamDiagnostic == nil || streaming.UsageDetail == nil {
		t.Fatalf("child detail rows lost: attempts=%d diagnostic=%v usage=%v",
			len(streaming.Attempts), streaming.StreamDiagnostic, streaming.UsageDetail)
	}

	okRow, err := store.GetRequestLog(ctx, "req_finished_ok")
	if err != nil {
		t.Fatal(err)
	}
	if okRow.Status != accounts.RequestStatusOK || okRow.FinishedAt == nil || !okRow.FinishedAt.Equal(finishedOK) || okRow.ErrorCode != "" {
		t.Fatalf("finished ok row changed: %+v", okRow)
	}
	errRow, err := store.GetRequestLog(ctx, "req_finished_error")
	if err != nil {
		t.Fatal(err)
	}
	if errRow.Status != accounts.RequestStatusError || errRow.ErrorKind != accounts.KindRateLimit ||
		errRow.ErrorCode != "4011" || errRow.ErrorMessage != "rate limited" ||
		errRow.FinishedAt == nil || !errRow.FinishedAt.Equal(finishedErr) {
		t.Fatalf("finished error row changed: %+v", errRow)
	}
	expiredOpen, err := store.GetRequestLog(ctx, "req_expired_open")
	if err != nil {
		t.Fatal(err)
	}
	if expiredOpen.Status != accounts.RequestStatusError || expiredOpen.FinishedAt == nil {
		t.Fatalf("corrupt detail-expired open row was not terminalised: %+v", expiredOpen)
	}
	expiredOK, err := store.GetRequestLog(ctx, "req_expired_ok")
	if err != nil {
		t.Fatal(err)
	}
	if expiredOK.Status != accounts.RequestStatusOK || expiredOK.FinishedAt == nil {
		t.Fatalf("terminal detail-expired row lost its finished_at: %+v", expiredOK)
	}

	// Idempotent: a second startup pass changes nothing.
	again, err := store.ReconcileOpenRequestLogs(ctx, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if again != 0 {
		t.Fatalf("second reconcile = %d, want 0", again)
	}
	streamingAgain, err := store.GetRequestLog(ctx, "req_streaming")
	if err != nil {
		t.Fatal(err)
	}
	if streamingAgain.FinishedAt == nil || !streamingAgain.FinishedAt.Equal(now) {
		t.Fatalf("idempotent pass rewrote finished_at: %v", streamingAgain.FinishedAt)
	}

	// Reconciliation runs before serving, so a request inserted afterwards must
	// remain open until it finishes normally.
	if err := store.InsertRequestLog(ctx, accounts.RequestLog{
		ID: "req_active", CreatedAt: now.Add(2 * time.Minute), Stream: true,
		Status: accounts.RequestStatusStarted, RequestedModel: "deepseek-v4.1-flash",
	}); err != nil {
		t.Fatal(err)
	}
	active, err := store.GetRequestLog(ctx, "req_active")
	if err != nil {
		t.Fatal(err)
	}
	if active.Status != accounts.RequestStatusStarted || active.FinishedAt != nil || active.ErrorCode != "" {
		t.Fatalf("active row interfered with reconciliation: %+v", active)
	}
}

func TestReconcileReasonSeparationAndTerminalCoherence(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	cutoff := now.Add(-time.Hour)

	seed := func(id string, status string, created time.Time, finished *time.Time) {
		t.Helper()
		if err := store.InsertRequestLog(ctx, accounts.RequestLog{
			ID: id, CreatedAt: created, FinishedAt: finished, Status: status,
			RequestedModel: "model-a",
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("startup_orphan", accounts.RequestStatusStarted, cutoff.Add(-time.Hour), nil)
	existingFinish := now.Add(-2 * time.Hour)
	seed("finished_with_finish", accounts.RequestStatusStarted, cutoff.Add(-time.Hour), &existingFinish)
	if _, err := store.DB().ExecContext(ctx,
		`UPDATE request_logs SET finished_at = ? WHERE id = 'finished_with_finish'`, formatTime(existingFinish)); err != nil {
		t.Fatal(err)
	}
	finishedOK := now.Add(-3 * time.Hour)
	seed("terminal_ok", accounts.RequestStatusOK, cutoff.Add(-time.Hour), &finishedOK)

	// Startup reconciliation uses the restart reason and leaves terminal rows alone.
	reconciled, err := store.ReconcileOpenRequestLogs(ctx, now)
	if err != nil || reconciled != 2 {
		t.Fatalf("startup reconcile = %d err=%v, want 2", reconciled, err)
	}
	startup, err := store.GetRequestLog(ctx, "startup_orphan")
	if err != nil {
		t.Fatal(err)
	}
	if startup.Status != accounts.RequestStatusError || startup.ErrorCode != accounts.RequestErrorCodeGatewayRestart ||
		startup.FinishedAt == nil || !startup.FinishedAt.Equal(now) {
		t.Fatalf("startup orphan = %+v", startup)
	}
	startupLifecycle, err := store.GetRequestLifecycle(ctx, "startup_orphan")
	if err != nil || startupLifecycle.State != RequestLifecycleTerminal || startupLifecycle.FinishedAt == nil {
		t.Fatalf("startup orphan lifecycle = %+v err=%v", startupLifecycle, err)
	}
	coherent, err := store.GetRequestLifecycle(ctx, "finished_with_finish")
	if err != nil || coherent.FinishedAt == nil || !coherent.FinishedAt.Equal(existingFinish) || coherent.State != RequestLifecycleTerminal {
		t.Fatalf("finished_at was cleared or state not terminal: %+v err=%v", coherent, err)
	}
	okRow, err := store.GetRequestLog(ctx, "terminal_ok")
	if err != nil || okRow.Status != accounts.RequestStatusOK || okRow.FinishedAt == nil || !okRow.FinishedAt.Equal(finishedOK) {
		t.Fatalf("terminal ok row reopened: %+v err=%v", okRow, err)
	}

	// Periodic stale scan distinguishes gateway_stale and preserves finished_at.
	seed("periodic_or_terminal", accounts.RequestStatusStreaming, cutoff.Add(-time.Hour), nil)
	periodic, err := store.ReconcileStaleRequestLogsWithReason(ctx, now.Add(time.Minute), 0, "gateway_stale")
	if err != nil || periodic != 1 {
		t.Fatalf("periodic reconcile = %d err=%v, want 1", periodic, err)
	}
	stale, err := store.GetRequestLog(ctx, "periodic_or_terminal")
	if err != nil {
		t.Fatal(err)
	}
	if stale.Status != accounts.RequestStatusError || stale.ErrorCode != "gateway_stale" ||
		stale.FinishedAt == nil || !stale.FinishedAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("periodic stale row = %+v", stale)
	}
	coherent, err = store.GetRequestLifecycle(ctx, "finished_with_finish")
	if err != nil || coherent.FinishedAt == nil || !coherent.FinishedAt.Equal(existingFinish) || coherent.State != RequestLifecycleTerminal {
		t.Fatalf("periodic reconcile cleared finished_at: %+v err=%v", coherent, err)
	}

	// Detail expiry must keep finished_at on open rows that already carry one,
	// and must not reopen terminal rows or clear their finished_at.
	for _, id := range []string{"startup_orphan", "periodic_or_terminal", "finished_with_finish", "terminal_ok"} {
		if _, err := store.DB().ExecContext(ctx,
			`UPDATE request_logs SET created_at = ? WHERE id = ?`, formatTime(now.Add(-30*24*time.Hour)), id); err != nil {
			t.Fatal(err)
		}
	}
	expired, err := store.ExpireRequestLogDetail(ctx, 7*24*time.Hour)
	if err != nil || expired < 1 {
		t.Fatalf("detail expiry = %d err=%v", expired, err)
	}
	for id, wantFinish := range map[string]time.Time{
		"startup_orphan":       now,
		"periodic_or_terminal": now.Add(time.Minute),
		"finished_with_finish": existingFinish,
		"terminal_ok":          finishedOK,
	} {
		row, err := store.GetRequestLog(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if row.FinishedAt == nil || !row.FinishedAt.Equal(wantFinish) {
			t.Fatalf("%s finished_at after expiry = %v, want %s", id, row.FinishedAt, wantFinish)
		}
		if !row.DetailExpired {
			t.Fatalf("%s detail not expired", id)
		}
	}
	okRow, err = store.GetRequestLog(ctx, "terminal_ok")
	if err != nil || okRow.Status != accounts.RequestStatusOK {
		t.Fatalf("detail expiry reopened terminal row: %+v err=%v", okRow, err)
	}
	coherent, err = store.GetRequestLifecycle(ctx, "finished_with_finish")
	if err != nil || coherent.State != RequestLifecycleTerminal || coherent.FinishedAt == nil || !coherent.FinishedAt.Equal(existingFinish) {
		t.Fatalf("detail expiry lifecycle incoherent: %+v err=%v", coherent, err)
	}
}
