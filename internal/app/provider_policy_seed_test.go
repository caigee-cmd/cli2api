package app_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/app"
	"github.com/caigee-cmd/cli2api/internal/config"
	applogs "github.com/caigee-cmd/cli2api/internal/logs"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

func TestAppStartupRestoresDistinctAccountProxies(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := sqlstore.OpenStore(filepath.Join(dataDir, "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.Create(ctx, accounts.CreateAccount{
		Name: "existing", Provider: "trae", Region: "cn", Enabled: false,
		ProxyURL: "http://user:secret@example.test:8080",
	})
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	// SeedMissing picks the oldest account's proxy; same-instant creates can
	// tie on created_at and then fall back to random id order.
	time.Sleep(2 * time.Millisecond)
	other, err := store.Create(ctx, accounts.CreateAccount{
		Name: "other", Provider: "trae", Region: "cn", Enabled: false,
		ProxyURL: "http://other.example:9090",
	})
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	a := app.New(config.Config{ProxyAPIKey: "key", QoderHome: t.TempDir(), DataDir: dataDir, RuntimeDir: t.TempDir()})
	defer a.Close()

	policy, found, err := a.Manager.Store().GetProviderPolicy(ctx, "trae", "cn")
	if err != nil || !found {
		t.Fatalf("seeded policy: found=%v err=%v", found, err)
	}
	if policy.ProxyURL != "http://user:secret@example.test:8080" {
		t.Fatalf("seeded policy proxy = %q", policy.ProxyURL)
	}

	raw, err := a.Manager.Store().ListRaw(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 2 {
		t.Fatalf("raw accounts = %d, want 2", len(raw))
	}
	rawByID := map[string]accounts.Account{}
	for _, item := range raw {
		rawByID[item.ID] = item
	}
	// The seeded policy copied this account's proxy, so startup clears the
	// duplicate and the account inherits. The other account's proxy differed
	// and stays as an override.
	if rawByID[account.ID].ProxyURL != "" {
		t.Fatalf("duplicate account proxy was kept: %#v", rawByID[account.ID])
	}
	if rawByID[other.ID].ProxyURL != "http://other.example:9090" {
		t.Fatalf("distinct account proxy was cleared: %#v", rawByID[other.ID])
	}

	effective, err := a.Manager.Store().Get(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if effective.ProxyURL != "http://user:secret@example.test:8080" {
		t.Fatalf("effective account proxy = %q", effective.ProxyURL)
	}
	otherEffective, err := a.Manager.Store().Get(ctx, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if otherEffective.ProxyURL != "http://other.example:9090" {
		t.Fatalf("effective override proxy = %q", otherEffective.ProxyURL)
	}
}

func TestAppStartupReconcilesAbandonedRequestLogs(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := sqlstore.OpenStore(filepath.Join(dataDir, "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now().UTC().Add(-applogs.StaleRequestThreshold - time.Minute)
	if err := store.InsertRequestLog(ctx, accounts.RequestLog{
		ID: "req_abandoned", CreatedAt: started, Stream: true,
		Status: accounts.RequestStatusStreaming, RequestedModel: "deepseek-v4.1-flash",
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	a := app.New(config.Config{ProxyAPIKey: "key", QoderHome: t.TempDir(), DataDir: dataDir, RuntimeDir: t.TempDir()})
	defer a.Close()

	row, err := a.Recorder.Store().GetRequestLog(ctx, "req_abandoned")
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != accounts.RequestStatusError ||
		row.ErrorKind != accounts.KindUnavailable ||
		row.ErrorCode != accounts.RequestErrorCodeGatewayRestart ||
		row.FinishedAt == nil {
		t.Fatalf("abandoned row not reconciled on startup: %+v", row)
	}
}

func TestAppStartupPreservesRecentRequestFromDrainingProcess(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := sqlstore.OpenStore(filepath.Join(dataDir, "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now().UTC()
	const requestID = "req_still_draining"
	if err := store.InsertRequestLog(ctx, accounts.RequestLog{
		ID: requestID, CreatedAt: started, Stream: true,
		Status: accounts.RequestStatusStreaming, RequestedModel: "deepseek-v4.1-flash",
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	app := app.New(config.Config{ProxyAPIKey: "key", QoderHome: t.TempDir(), DataDir: dataDir, RuntimeDir: t.TempDir()})
	defer app.Close()

	row, err := app.Recorder.Store().GetRequestLog(ctx, requestID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != accounts.RequestStatusStreaming || row.FinishedAt != nil || row.ErrorCode != "" {
		t.Fatalf("recent request was changed by the new process: %+v", row)
	}
}
