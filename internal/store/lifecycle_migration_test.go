package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func openStoreBeforeLifecycleMigration(t *testing.T, path string) *Store {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaMigrationsDDL); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	store := &Store{db: db}
	ctx := context.Background()
	for _, migration := range sqliteMigrations {
		if migration.filename == requestLifecycleMigrationFilename {
			break
		}
		if err := store.applyMigration(ctx, migration); err != nil {
			_ = db.Close()
			t.Fatalf("apply %s: %v", migration.filename, err)
		}
	}
	return store
}

func lifecycleMigrationForTest(t *testing.T) sqliteMigration {
	t.Helper()
	for _, migration := range sqliteMigrations {
		if migration.filename == requestLifecycleMigrationFilename {
			return migration
		}
	}
	t.Fatalf("migration %s not registered", requestLifecycleMigrationFilename)
	return sqliteMigration{}
}

func TestLifecycleMigrationIsRepeatableAndRollsBackFailure(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "repeat.db")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	before := schemaMigrationCount(t, store)
	if err := store.runMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.runMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	if got := schemaMigrationCount(t, store); got != before {
		t.Fatalf("re-running migrations changed count: %d -> %d", before, got)
	}
	// Simulate a pre-release database that has the schema but no migration
	// record: the guarded apply must converge again without duplicating DDL.
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM schema_migrations WHERE filename = ?`, requestLifecycleMigrationFilename); err != nil {
		t.Fatal(err)
	}
	if err := store.applyMigration(ctx, lifecycleMigrationForTest(t)); err != nil {
		t.Fatalf("reapply lifecycle migration: %v", err)
	}
	if got := schemaMigrationCount(t, store); got != before {
		t.Fatalf("reapplied migration count = %d, want %d", got, before)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// A failure at the final check-in index must roll back every earlier DDL
	// statement in the same migration transaction, then recover once fixed.
	brokenPath := filepath.Join(t.TempDir(), "broken.db")
	broken := openStoreBeforeLifecycleMigration(t, brokenPath)
	if _, err := broken.DB().ExecContext(ctx, `DROP TABLE checkin_records`); err != nil {
		t.Fatal(err)
	}
	migration := lifecycleMigrationForTest(t)
	if err := broken.applyMigration(ctx, migration); err == nil {
		t.Fatal("migration unexpectedly succeeded without checkin_records")
	}
	var columns int
	if err := broken.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('request_logs') WHERE name = 'lifecycle_state'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 0 {
		t.Fatalf("failed migration left lifecycle_state column behind")
	}
	var tables int
	if err := broken.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('response_states', 'state_events')`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatalf("failed migration left %d new tables behind", tables)
	}
	var recorded int
	if err := broken.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE filename = ?`, migration.filename).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != 0 {
		t.Fatal("failed migration recorded a schema_migrations row")
	}
	if _, err := broken.DB().ExecContext(ctx, `CREATE TABLE checkin_records (
  id TEXT PRIMARY KEY,
  account_id TEXT NOT NULL,
  status TEXT NOT NULL,
  message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
)`); err != nil {
		t.Fatal(err)
	}
	if err := broken.applyMigration(ctx, migration); err != nil {
		t.Fatalf("migration did not recover after schema repair: %v", err)
	}
	if err := broken.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleMigrationPreservesLegacyRowsAndBackfillsStates(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")
	legacy := openStoreBeforeLifecycleMigration(t, path)
	base := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	if _, err := legacy.DB().ExecContext(ctx, `
INSERT INTO request_logs (id, created_at, finished_at, stream, status, requested_model)
VALUES
  ('legacy_started', ?, NULL, 0, 'started', 'm'),
  ('legacy_attempting', ?, NULL, 0, 'attempting', 'm'),
  ('legacy_streaming', ?, NULL, 1, 'streaming', 'm'),
  ('legacy_ok', ?, ?, 0, 'ok', 'm')`,
		formatTime(base), formatTime(base.Add(time.Second)), formatTime(base.Add(2*time.Second)),
		formatTime(base.Add(3*time.Second)), formatTime(base.Add(4*time.Second))); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.DB().ExecContext(ctx, `
INSERT INTO checkin_records (id, account_id, status, message, created_at)
VALUES ('checkin_old', 'acc_legacy', 'success', 'kept', ?)`, formatTime(base)); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	want := map[string]RequestLifecycleState{
		"legacy_started":    RequestLifecycleStarted,
		"legacy_attempting": RequestLifecycleAttempting,
		"legacy_streaming":  RequestLifecycleStreaming,
		"legacy_ok":         RequestLifecycleTerminal,
	}
	for id, state := range want {
		lifecycle, err := store.GetRequestLifecycle(ctx, id)
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		if lifecycle.State != state || lifecycle.StateVersion != 1 {
			t.Fatalf("%s lifecycle = %+v, want state=%s version=1", id, lifecycle, state)
		}
		if lifecycle.LastTransitionAt.IsZero() {
			t.Fatalf("%s last_transition_at is zero", id)
		}
	}
	attempting, _ := store.GetRequestLifecycle(ctx, "legacy_attempting")
	if attempting.AttemptingAt == nil || !attempting.AttemptingAt.Equal(base.Add(time.Second)) {
		t.Fatalf("legacy attempting_at = %v", attempting.AttemptingAt)
	}
	streaming, _ := store.GetRequestLifecycle(ctx, "legacy_streaming")
	if streaming.AttemptingAt == nil || streaming.StreamingAt == nil {
		t.Fatalf("legacy streaming timestamps = %+v", streaming)
	}
	ok, _ := store.GetRequestLifecycle(ctx, "legacy_ok")
	if ok.FinishedAt == nil || !ok.FinishedAt.Equal(base.Add(4*time.Second)) {
		t.Fatalf("legacy ok finished_at = %v", ok.FinishedAt)
	}
	var checkins int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM checkin_records WHERE id = 'checkin_old'`).Scan(&checkins); err != nil || checkins != 1 {
		t.Fatalf("legacy checkin count = %d err=%v", checkins, err)
	}

	for _, name := range []string{
		"request_logs_lifecycle_state",
		"request_logs_open_lifecycle",
		"response_states_expires_at",
		"state_events_entity_version",
		"checkin_records_created_at",
	} {
		var found int
		if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, name).Scan(&found); err != nil {
			t.Fatal(err)
		}
		if found != 1 {
			t.Fatalf("index %s missing", name)
		}
	}
}

func TestCheckinRetentionIndexAndPurge(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	old := time.Now().UTC().Add(-40 * 24 * time.Hour)
	recent := time.Now().UTC().Add(-time.Hour)
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "retention", Provider: "qoder", Region: "global"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO checkin_records (id, account_id, status, message, created_at)
VALUES ('old', ?, 'success', 'old', ?), ('recent', ?, 'success', 'recent', ?)`,
		account.ID, formatTime(old), account.ID, formatTime(recent)); err != nil {
		t.Fatal(err)
	}
	deleted, err := store.PurgeCheckinRecords(ctx, 30*24*time.Hour)
	if err != nil || deleted != 1 {
		t.Fatalf("purge checkin deleted=%d err=%v", deleted, err)
	}
	var count int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM checkin_records WHERE id = 'recent'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("recent checkin count=%d err=%v", count, err)
	}
}

func TestSecretMigrationMetadataMigrationIsRepeatable(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	var migration sqliteMigration
	for _, item := range sqliteMigrations {
		if item.filename == secretMigrationMetadataFilename {
			migration = item
			break
		}
	}
	if migration.filename == "" {
		t.Fatal("049 secret migration metadata migration not registered")
	}
	for pass := 0; pass < 2; pass++ {
		if _, err := store.DB().ExecContext(ctx, `DELETE FROM schema_migrations WHERE filename = ?`, migration.filename); err != nil {
			t.Fatal(err)
		}
		if err := store.applyMigration(ctx, migration); err != nil {
			t.Fatalf("apply 049 pass %d: %v", pass, err)
		}
	}
	for _, column := range []string{"backup_path", "backup_sha256", "backup_quick_check", "backup_verified_at", "min_compatible_version"} {
		var count int
		if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('secret_migration_state') WHERE name = ?`, column).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("secret_migration_state column %s count = %d", column, count)
		}
	}
}

func TestCheckinRetentionDefaultsTo730Days(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "checkin-default-retention", Provider: "qoder", Region: "global"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := store.DB().ExecContext(ctx, `
UPDATE accounts SET last_checkin_status = 'success', last_checkin_msg = 'latest', last_checkin_at = ? WHERE id = ?`,
		formatTime(now), account.ID); err != nil {
		t.Fatal(err)
	}
	for id, created := range map[string]time.Time{
		"too_old":   now.Add(-800 * 24 * time.Hour),
		"in_window": now.Add(-700 * 24 * time.Hour),
		"recent":    now.Add(-time.Hour),
	} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO checkin_records (id, account_id, status, message, created_at) VALUES (?, ?, 'success', 'ok', ?)`,
			id, account.ID, formatTime(created)); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := store.PurgeCheckinRecords(ctx, 0)
	if err != nil || deleted != 1 {
		t.Fatalf("default check-in purge deleted=%d err=%v, want 1", deleted, err)
	}
	var count int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM checkin_records WHERE account_id = ?`, account.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("check-in history count = %d, want 2 (700-day and recent rows)", count)
	}
	updated, err := store.Get(ctx, account.ID)
	if err != nil || updated.LastCheckinStatus != "success" || updated.LastCheckinMsg != "latest" {
		t.Fatalf("account latest check-in summary was not preserved: %+v err=%v", updated, err)
	}
}
