package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestRequestAttemptOutcomeFactsRoundTrip(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	parent := accounts.RequestLog{
		ID: "req-outcome", CreatedAt: now, Status: accounts.RequestStatusOK,
		UpstreamTerminal: "done", DownstreamTerminal: "done", FlushState: "ok", RequestState: "sent",
	}
	if err := store.InsertRequestLog(ctx, parent); err != nil {
		t.Fatal(err)
	}
	attempt := accounts.RequestAttempt{
		ID: "att-outcome", RequestID: parent.ID, AttemptIndex: 0, AccountID: "acc",
		StartedAt: now, Status: accounts.AttemptStatusOK, RequestState: "sent", RequestSent: true,
		Sequence: 7, AttemptKind: "classifier", Model: "m", Phase: "response",
		InternalRetries: 1, ErrorCode: "none",
	}
	if err := store.InsertRequestAttempt(ctx, attempt); err != nil {
		t.Fatal(err)
	}
	log, err := store.GetRequestLog(ctx, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(log.Attempts) != 1 {
		t.Fatalf("attempts = %d", len(log.Attempts))
	}
	got := log.Attempts[0]
	if got.RequestState != "sent" || !got.RequestSent || got.Sequence != 7 || got.AttemptKind != "classifier" || got.InternalRetries != 1 {
		t.Fatalf("attempt facts not persisted: %+v", got)
	}
	if log.UpstreamTerminal != "done" || log.DownstreamTerminal != "done" || log.FlushState != "ok" {
		t.Fatalf("request terminal facts not persisted: %+v", log)
	}
}
