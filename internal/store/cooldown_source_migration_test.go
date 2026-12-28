package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestCooldownSourceMigrationPreservesLegacyRowsAndAllowsDualSources(t *testing.T) {
	ctx := context.Background()
	databasePath := filepath.Join(t.TempDir(), "legacy.db")
	database, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	legacy := &Store{db: database}
	if _, err := database.ExecContext(ctx, schemaMigrationsDDL); err != nil {
		t.Fatal(err)
	}
	// Apply everything before the cooldown source migration.
	for _, migration := range sqliteMigrations[:len(sqliteMigrations)-1] {
		if err := legacy.applyMigration(ctx, migration); err != nil {
			t.Fatal(err)
		}
	}
	until := formatTime(time.Now().Add(time.Hour).UTC())
	if _, err := database.ExecContext(ctx, `
INSERT INTO account_cooldowns (account_id, model, down_until, backoff_level, kind, message, updated_at, model_kind)
VALUES ('acc-1', '', ?, 2, 'quota', 'quota exhausted', ?, ''),
       ('acc-1', 'glm-5.2', ?, 1, 'rate_limit', '429', ?, 'rate_limit')`, until, until, until, until); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := OpenStore(databasePath)
	if err != nil {
		t.Fatalf("open store after migration: %v", err)
	}
	defer store.Close()
	rows, err := store.LoadCooldowns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("legacy rows after migration = %+v, want 2", rows)
	}
	for _, row := range rows {
		if row.Source != accounts.CooldownSourceUpstream {
			t.Fatalf("legacy row source = %q, want upstream: %+v", row.Source, row)
		}
	}

	// The new primary key accepts both clocks for the same account/model.
	if err := store.SaveCooldowns(ctx, "acc-1", []accounts.CooldownRow{
		{AccountID: "acc-1", Source: accounts.CooldownSourceUpstream, DownUntil: time.Now().Add(time.Hour), Kind: accounts.KindQuota},
		{AccountID: "acc-1", Source: accounts.CooldownSourceGateway, DownUntil: time.Now().Add(30 * time.Second), Kind: accounts.KindNotReady},
		{AccountID: "acc-1", Model: "glm-5.2", Source: accounts.CooldownSourceUpstream, DownUntil: time.Now().Add(time.Minute), Kind: accounts.KindRateLimit, ModelKind: accounts.KindRateLimit},
		{AccountID: "acc-1", Model: "glm-5.2", Source: accounts.CooldownSourceGateway, DownUntil: time.Now().Add(20 * time.Second), Kind: accounts.KindUnavailable, ModelKind: accounts.KindUnavailable},
	}); err != nil {
		t.Fatalf("save dual-source cooldowns: %v", err)
	}
	rows, err = store.LoadCooldowns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("dual-source rows = %+v, want 4", rows)
	}
}
