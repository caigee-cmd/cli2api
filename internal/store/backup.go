package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"

	_ "modernc.org/sqlite"
)

// sqliteBackupNamePattern matches only files produced by Backup. Pruning must
// never delete an unrelated qoder-*.db file an operator placed in the backup
// directory.
var sqliteBackupNamePattern = regexp.MustCompile(`^qoder-[0-9]{8}T[0-9]{6}\.[0-9]{9}Z\.db$`)

// sqliteBackupVerification is the evidence recorded before a backup is used
// for a migration or update. SHA256 covers the exact published bytes and
// QuickCheck is the literal result returned by SQLite PRAGMA quick_check.
type sqliteBackupVerification struct {
	Path       string
	SHA256     string
	Size       int64
	QuickCheck string
	VerifiedAt time.Time
}

func (s *Store) Backup(ctx context.Context, directory string, keep int) (accounts.Backup, error) {
	backup, _, err := s.createVerifiedBackup(ctx, directory, keep)
	return backup, err
}

func (s *Store) createVerifiedBackup(ctx context.Context, directory string, keep int) (accounts.Backup, sqliteBackupVerification, error) {
	if s == nil || s.db == nil {
		return accounts.Backup{}, sqliteBackupVerification{}, fmt.Errorf("sqlite store unavailable")
	}
	directory = filepath.Clean(strings.TrimSpace(directory))
	if directory == "." || directory == "" {
		return accounts.Backup{}, sqliteBackupVerification{}, fmt.Errorf("backup directory required")
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return accounts.Backup{}, sqliteBackupVerification{}, fmt.Errorf("create backup directory: %w", err)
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
		return accounts.Backup{}, sqliteBackupVerification{}, fmt.Errorf("snapshot sqlite: %w", err)
	}
	if err := os.Chmod(tempPath, 0o600); err != nil {
		return accounts.Backup{}, sqliteBackupVerification{}, fmt.Errorf("secure sqlite backup: %w", err)
	}
	verification, err := verifySQLiteBackupDetailed(ctx, tempPath)
	if err != nil {
		return accounts.Backup{}, sqliteBackupVerification{}, err
	}
	if err := os.Rename(tempPath, finalPath); err != nil {
		return accounts.Backup{}, sqliteBackupVerification{}, fmt.Errorf("publish sqlite backup: %w", err)
	}
	published = true
	verification.Path = finalPath
	verification.VerifiedAt = time.Now().UTC()
	if err := s.pruneAfterBackup(ctx, directory, keep, name); err != nil {
		return accounts.Backup{}, sqliteBackupVerification{}, err
	}
	return accounts.Backup{Name: name, Path: finalPath, CreatedAt: createdAt}, verification, nil
}

func verifySQLiteBackup(ctx context.Context, path string) error {
	_, err := verifySQLiteBackupDetailed(ctx, path)
	return err
}

func verifySQLiteBackupDetailed(ctx context.Context, path string) (sqliteBackupVerification, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return sqliteBackupVerification{}, fmt.Errorf("sqlite backup path required")
	}
	info, err := os.Stat(path)
	if err != nil {
		return sqliteBackupVerification{}, fmt.Errorf("stat sqlite backup: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return sqliteBackupVerification{}, fmt.Errorf("sqlite backup must be a non-empty regular file")
	}
	digest, err := hashFileSHA256(path)
	if err != nil {
		return sqliteBackupVerification{}, fmt.Errorf("hash sqlite backup: %w", err)
	}
	db, err := sql.Open("sqlite", sqliteBackupReadOnlyDSN(path))
	if err != nil {
		return sqliteBackupVerification{}, fmt.Errorf("open sqlite backup: %w", err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	rows, err := db.QueryContext(ctx, "PRAGMA quick_check")
	if err != nil {
		return sqliteBackupVerification{}, fmt.Errorf("sqlite quick_check: %w", err)
	}
	results := make([]string, 0, 2)
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			_ = rows.Close()
			return sqliteBackupVerification{}, fmt.Errorf("read sqlite quick_check: %w", err)
		}
		results = append(results, value)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return sqliteBackupVerification{}, fmt.Errorf("sqlite quick_check: %w", err)
	}
	if err := rows.Close(); err != nil {
		return sqliteBackupVerification{}, fmt.Errorf("close sqlite quick_check: %w", err)
	}
	if len(results) != 1 || results[0] != "ok" {
		return sqliteBackupVerification{}, fmt.Errorf("sqlite quick_check failed: %s", strings.Join(results, "; "))
	}

	fkRows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return sqliteBackupVerification{}, fmt.Errorf("sqlite foreign_key_check: %w", err)
	}
	violation := fkRows.Next()
	if err := fkRows.Err(); err != nil {
		_ = fkRows.Close()
		return sqliteBackupVerification{}, fmt.Errorf("sqlite foreign_key_check: %w", err)
	}
	if err := fkRows.Close(); err != nil {
		return sqliteBackupVerification{}, fmt.Errorf("close sqlite foreign_key_check: %w", err)
	}
	if violation {
		return sqliteBackupVerification{}, fmt.Errorf("sqlite backup has foreign key violations")
	}

	var schemaCount int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type IN ('table','index','view','trigger')").Scan(&schemaCount); err != nil {
		return sqliteBackupVerification{}, fmt.Errorf("read sqlite backup schema: %w", err)
	}
	if schemaCount == 0 {
		return sqliteBackupVerification{}, fmt.Errorf("sqlite backup contains no schema")
	}
	return sqliteBackupVerification{
		Path: path, SHA256: digest, Size: info.Size(), QuickCheck: "ok", VerifiedAt: time.Now().UTC(),
	}, nil
}

func hashFileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func sqliteBackupReadOnlyDSN(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		absolute = path
	}
	slashed := filepath.ToSlash(absolute)
	slashed = strings.TrimPrefix(slashed, "/")
	uri := url.URL{Scheme: "file", Path: "/" + slashed}
	return uri.String() + "?mode=ro&immutable=1"
}

// Both update and schema snapshots share a directory with the evidence checked
// on every secure startup. A schema snapshot may run before migration 049, so
// distinguish an absent backup_path column from an error reading the marker.
func (s *Store) pruneAfterBackup(ctx context.Context, directory string, keep int, published string) error {
	if keep <= 0 {
		keep = 3
	}
	var hasPath bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM pragma_table_info('secret_migration_state') WHERE name = 'backup_path'
	)`).Scan(&hasPath); err != nil {
		return fmt.Errorf("check migration evidence before pruning: %w", err)
	}
	var evidence string
	if hasPath {
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT backup_path FROM secret_migration_state WHERE id = 1), '')`).Scan(&evidence); err != nil {
			return fmt.Errorf("read migration evidence before pruning: %w", err)
		}
	}
	return pruneSQLiteBackups(directory, keep, published, filepath.Base(evidence))
}

func pruneSQLiteBackups(directory string, keep int, protected ...string) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return fmt.Errorf("list sqlite backups: %w", err)
	}
	// ReadDir sorts by filename, which includes the fixed-width UTC timestamp.
	// Reserve slots for the published snapshot and active evidence first. They
	// must both survive even with keep=1 or a backwards clock adjustment.
	backups := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if slices.Contains(protected, name) {
			keep--
			continue
		}
		if isDeployCutoverResidue(name) {
			if err := os.Remove(filepath.Join(directory, name)); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("prune deploy residue %s: %w", name, err)
			}
			continue
		}
		if sqliteBackupNamePattern.MatchString(name) || sqliteEncryptedBackupNamePattern.MatchString(name) {
			backups = append(backups, name)
		}
	}
	keep = min(len(backups), max(0, keep))
	for _, name := range backups[:len(backups)-keep] {
		if err := os.Remove(filepath.Join(directory, name)); err != nil {
			return fmt.Errorf("prune sqlite backup %s: %w", name, err)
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
	// Only remove WAL sidecars belonging to an official snapshot. A file
	// such as operator.db-wal may still be part of a live SQLite database.
	base, suffix, ok := strings.Cut(name, ".db-")
	return ok && (suffix == "shm" || suffix == "wal") && sqliteBackupNamePattern.MatchString(base+".db")
}
