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
	// Detail-expired rows keep finished_at NULL by retention design; even an
	// expired row whose status is still in-flight must stay untouched.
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
	if reconciled != 2 {
		t.Fatalf("reconciled = %d, want 2 (streaming + started)", reconciled)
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
	for _, id := range []string{"req_expired_open", "req_expired_ok"} {
		row, err := store.GetRequestLog(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if row.FinishedAt != nil || row.ErrorCode != "" || row.ErrorKind != "" {
			t.Fatalf("detail-expired row %s changed: %+v", id, row)
		}
	}
	expiredOpen, err := store.GetRequestLog(ctx, "req_expired_open")
	if err != nil {
		t.Fatal(err)
	}
	if expiredOpen.Status != accounts.RequestStatusStreaming {
		t.Fatalf("detail-expired open row status changed: %q", expiredOpen.Status)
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
