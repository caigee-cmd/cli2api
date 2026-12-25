package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// sqliteNeedsSchemaMigration reports whether an existing database file lacks
// the current migration set. A missing schema_migrations table on an existing
// file is treated as pending migrations so the pre-migration backup is
// verified before the first DDL runs.
func sqliteNeedsSchemaMigration(ctx context.Context, db *sql.DB) (bool, error) {
	if _, err := db.ExecContext(ctx, schemaMigrationsDDL); err != nil {
		return false, fmt.Errorf("create schema migrations table: %w", err)
	}
	var applied int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&applied); err != nil {
		return false, fmt.Errorf("count applied migrations: %w", err)
	}
	return applied < len(sqliteMigrations), nil
}

// schemaMigrationBackupDir resolves the verified backup directory for a
// migration. Production startup passes <dataDir>/backups; tests and tools that
// open a store directly fall back to <dbDir>/backups.
func (s *Store) schemaMigrationBackupDir() string {
	if s == nil {
		return ""
	}
	if dir := strings.TrimSpace(s.schemaBackupDir); dir != "" {
		return filepath.Clean(dir)
	}
	if dir := strings.TrimSpace(s.path); dir != "" && !strings.Contains(dir, "?") {
		return filepath.Join(filepath.Dir(dir), "backups")
	}
	return ""
}

// runMigrationsWithBackup is the fail-closed entry point for OpenStore:
// integrity check -> verified pre-migration backup -> migrations. When the
// database is new or already fully migrated, no backup is required.
func (s *Store) runMigrationsWithBackup(ctx context.Context) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("sqlite store unavailable")
	}
	var stat os.FileInfo
	var err error
	if s.path != "" && !strings.Contains(s.path, "?") {
		stat, err = os.Stat(s.path)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("stat sqlite database: %w", err)
		}
	}
	existingNonEmpty := stat != nil && stat.Size() > 0
	if existingNonEmpty {
		if err := sqliteQuickCheck(ctx, s.db); err != nil {
			return fmt.Errorf("refuse sqlite migration on corrupt database: %w", err)
		}
	}
	pending, err := sqliteNeedsSchemaMigration(ctx, s.db)
	if err != nil {
		return err
	}
	// A new or empty file creates schema_migrations itself; only an existing
	// non-empty database with pending migrations needs a verified backup.
	if pending && existingNonEmpty {
		dir := s.schemaMigrationBackupDir()
		if dir == "" {
			return fmt.Errorf("schema migration backup directory required")
		}
		evidence, err := s.createSchemaMigrationBackup(ctx, dir, 3)
		if err != nil {
			return fmt.Errorf("pre-migration backup failed: %w", err)
		}
		if evidence.SHA256 == "" || evidence.QuickCheck != "ok" || evidence.Size <= 0 {
			return fmt.Errorf("pre-migration backup missing SHA-256/quick_check evidence")
		}
		if _, err := verifySchemaMigrationBackupEvidence(ctx, evidence, s.secrets, schemaMigrationBackupPurpose(s.path)); err != nil {
			return fmt.Errorf("re-verify pre-migration backup: %w", err)
		}
		s.lastSchemaBackup = evidence
	}
	return s.runMigrations(ctx)
}

// sqliteQuickCheck is the fail-closed structural check required before any
// migration runs on an existing database. foreign_key_check is intentionally
// not part of the open gate: legacy operator databases may predate foreign
// keys and must still be validated by quick_check and backed up before DDL.
func sqliteQuickCheck(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("sqlite store unavailable")
	}
	rows, err := db.QueryContext(ctx, "PRAGMA quick_check")
	if err != nil {
		return fmt.Errorf("sqlite quick_check: %w", err)
	}
	results := make([]string, 0, 2)
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read sqlite quick_check: %w", err)
		}
		results = append(results, value)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("sqlite quick_check: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close sqlite quick_check: %w", err)
	}
	if len(results) != 1 || results[0] != "ok" {
		return fmt.Errorf("sqlite quick_check failed: %s", strings.Join(results, "; "))
	}
	return nil
}
