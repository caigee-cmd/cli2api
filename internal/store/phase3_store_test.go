package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestOpenStoreAppliesConnectionPragmasAfterRecycle(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "pragmas.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.DB().SetMaxIdleConns(0)
	var busy int
	if err := store.DB().QueryRow("PRAGMA busy_timeout").Scan(&busy); err != nil {
		t.Fatal(err)
	}
	if busy != 5000 {
		t.Fatalf("busy_timeout = %d, want 5000", busy)
	}
	var syncMode int
	if err := store.DB().QueryRow("PRAGMA synchronous").Scan(&syncMode); err != nil {
		t.Fatal(err)
	}
	if syncMode != 1 {
		t.Fatalf("synchronous = %d, want 1 (NORMAL)", syncMode)
	}
	var journal string
	if err := store.DB().QueryRow("PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(journal, "wal") {
		t.Fatalf("journal_mode = %q, want wal", journal)
	}
	var cacheSize int
	if err := store.DB().QueryRow("PRAGMA cache_size").Scan(&cacheSize); err != nil {
		t.Fatal(err)
	}
	if cacheSize != -8192 {
		t.Fatalf("cache_size = %d, want -8192 (~8MiB)", cacheSize)
	}
	var tempStore int
	if err := store.DB().QueryRow("PRAGMA temp_store").Scan(&tempStore); err != nil {
		t.Fatal(err)
	}
	// 0=default, 1=file, 2=memory
	if tempStore != 2 {
		t.Fatalf("temp_store = %d, want 2 (MEMORY)", tempStore)
	}
}

func TestApplyMigrationRollsBackPartialDDLAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "migrate.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	before := schemaMigrationCount(t, store)
	bad := sqliteMigration{
		filename: "999_phase3_bad.sql",
		sql:      "CREATE TABLE phase3_partial (id TEXT PRIMARY KEY);\nINSERT INTO phase3_missing_table VALUES (1);",
	}
	if err := store.applyMigration(ctx, bad); err == nil {
		t.Fatal("invalid migration unexpectedly succeeded")
	}
	var exists int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='phase3_partial'`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists != 0 {
		t.Fatal("failed migration left partial DDL behind")
	}
	if got := schemaMigrationCount(t, store); got != before {
		t.Fatalf("failed migration recorded a row: %d -> %d", before, got)
	}
	if err := store.runMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	if got := schemaMigrationCount(t, store); got != before {
		t.Fatalf("re-running migrations changed count: %d -> %d", before, got)
	}
	if err := store.applyMigration(ctx, sqliteMigrations[len(sqliteMigrations)-1]); err != nil {
		t.Fatalf("applying an already-recorded migration failed: %v", err)
	}
}

func schemaMigrationCount(t *testing.T, store *Store) int {
	t.Helper()
	var count int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestVerifySQLiteBackupRejectsCorruptAndForeignKeyBrokenFiles(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	corrupt := filepath.Join(dir, "corrupt.db")
	if err := os.WriteFile(corrupt, []byte("not a sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifySQLiteBackup(ctx, corrupt); err == nil {
		t.Fatal("corrupt backup unexpectedly passed verification")
	}

	broken := filepath.Join(dir, "fk.db")
	db, err := sql.Open("sqlite", broken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE parent (id TEXT PRIMARY KEY); CREATE TABLE child (id TEXT PRIMARY KEY, parent_id TEXT REFERENCES parent(id));`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO child (id, parent_id) VALUES ('c1', 'missing');`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := verifySQLiteBackup(ctx, broken); err == nil {
		t.Fatal("backup with foreign key violation unexpectedly passed verification")
	}
}

func TestPruneSQLiteBackupsUsesNameOrderAndIgnoresUnrelatedFiles(t *testing.T) {
	dir := t.TempDir()
	oldest := "qoder-20260101T000000.000000000Z.db"
	middle := "qoder-20260102T000000.000000000Z.db"
	newest := "qoder-20260103T000000.000000000Z.db"
	decoy := "qoder-important.db"
	temp := newest + ".tmp"
	for _, name := range []string{oldest, middle, newest, decoy, temp} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Invert mtimes so a modtime sort would keep the wrong file.
	now := time.Now()
	if err := os.Chtimes(filepath.Join(dir, newest), now.Add(-3*time.Hour), now.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, oldest), now.Add(3*time.Hour), now.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := pruneSQLiteBackups(dir, 1); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{oldest, middle} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("old backup %s was not pruned", name)
		}
	}
	for _, name := range []string{newest, decoy, temp} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("file %s should have survived pruning: %v", name, err)
		}
	}
}

func TestBackupLeavesNoTempFileOnCanceledContext(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "cancel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.Create(context.Background(), accounts.CreateAccount{Name: "A", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "backups")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Backup(ctx, dir, 5); err == nil {
		t.Fatal("canceled backup unexpectedly succeeded")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("canceled backup left temp file %s", entry.Name())
		}
	}
}
