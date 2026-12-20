package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"

	_ "modernc.org/sqlite"
)

// sqliteBackupNamePattern matches only files produced by Backup. Pruning must
// never delete an unrelated qoder-*.db file an operator placed in the backup
// directory.
var sqliteBackupNamePattern = regexp.MustCompile(`^qoder-[0-9]{8}T[0-9]{6}\.[0-9]{9}Z\.db$`)

func (s *Store) Backup(ctx context.Context, directory string, keep int) (accounts.Backup, error) {
	if s == nil || s.db == nil {
		return accounts.Backup{}, fmt.Errorf("sqlite store unavailable")
	}
	directory = filepath.Clean(strings.TrimSpace(directory))
	if directory == "." || directory == "" {
		return accounts.Backup{}, fmt.Errorf("backup directory required")
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return accounts.Backup{}, fmt.Errorf("create backup directory: %w", err)
	}
	createdAt := time.Now().UTC()
	name := "qoder-" + createdAt.Format("20060102T150405.000000000Z") + ".db"
	finalPath := filepath.Join(directory, name)
	tempPath := finalPath + ".tmp"
	_ = os.Remove(tempPath)
	published := false
	defer func() {
		if !published {
			_ = os.Remove(tempPath)
		}
	}()

	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", tempPath); err != nil {
		return accounts.Backup{}, fmt.Errorf("snapshot sqlite: %w", err)
	}
	if err := verifySQLiteBackup(ctx, tempPath); err != nil {
		return accounts.Backup{}, err
	}
	if err := os.Chmod(tempPath, 0o600); err != nil {
		return accounts.Backup{}, fmt.Errorf("secure sqlite backup: %w", err)
	}
	if err := os.Rename(tempPath, finalPath); err != nil {
		return accounts.Backup{}, fmt.Errorf("publish sqlite backup: %w", err)
	}
	published = true
	if keep <= 0 {
		keep = 3
	}
	if err := pruneSQLiteBackups(directory, keep); err != nil {
		return accounts.Backup{}, err
	}
	return accounts.Backup{Name: name, Path: finalPath, CreatedAt: createdAt}, nil
}

func verifySQLiteBackup(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return fmt.Errorf("open sqlite backup: %w", err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return fmt.Errorf("verify sqlite backup: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("verify sqlite backup: %s", result)
	}
	rows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("verify sqlite backup foreign keys: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		return fmt.Errorf("verify sqlite backup: foreign key violation")
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("verify sqlite backup foreign keys: %w", err)
	}
	return nil
}

func pruneSQLiteBackups(directory string, keep int) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return fmt.Errorf("list sqlite backups: %w", err)
	}
	type candidate struct {
		name string
	}
	backups := make([]candidate, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		// Deploy cutover dumps (qoder.db.pre-*) and leftover WAL sidecars are
		// not Backup() outputs; drop them so /data/backups cannot silently
		// grow to hundreds of megabytes across releases.
		if isDeployCutoverResidue(name) {
			if err := os.Remove(filepath.Join(directory, name)); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("prune deploy residue %s: %w", name, err)
			}
			continue
		}
		if !sqliteBackupNamePattern.MatchString(name) {
			continue
		}
		backups = append(backups, candidate{name: name})
	}
	// Names embed a fixed-width UTC timestamp; sorting by name keeps the
	// newest backup even when mtimes were altered by a copy or backup tool.
	sort.Slice(backups, func(i, j int) bool { return backups[i].name > backups[j].name })
	if len(backups) <= keep {
		return nil
	}
	for _, backup := range backups[keep:] {
		if err := os.Remove(filepath.Join(directory, backup.name)); err != nil {
			return fmt.Errorf("prune sqlite backup %s: %w", backup.name, err)
		}
	}
	return nil
}

func isDeployCutoverResidue(name string) bool {
	if strings.HasPrefix(name, "qoder.db.pre-") {
		return true
	}
	if strings.HasPrefix(name, "qoder.db.bak") {
		return true
	}
	return strings.HasSuffix(name, ".db-shm") || strings.HasSuffix(name, ".db-wal")
}
