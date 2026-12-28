package update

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
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
)

const (
	DefaultBackupRetention = 3
	MaxBackupRetention     = 20
)

type BackupVerification struct {
	Path       string
	SHA256     string
	Size       int64
	QuickCheck string
}

// ParseBackupRetention validates the explicit backup retention setting. Values
// outside 1..20 are rejected instead of silently falling back to a default.
func ParseBackupRetention(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultBackupRetention, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > MaxBackupRetention {
		return 0, fmt.Errorf("CLI2API_BACKUP_RETENTION must be between 1 and %d", MaxBackupRetention)
	}
	return value, nil
}

func BackupRetentionFromEnv() (int, error) {
	return ParseBackupRetention(os.Getenv("CLI2API_BACKUP_RETENTION"))
}

// HashFileSHA256 streams a file through SHA-256.
func HashFileSHA256(path string) (string, error) {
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

// ValidateSHA256 accepts a bare 64-hex digest or a sha256:<digest> value and
// returns the canonical lowercase hex form.
func ValidateSHA256(value string) (string, error) {
	value = strings.TrimSpace(strings.ToLower(value))
	value = strings.TrimPrefix(value, "sha256:")
	if len(value) != 64 {
		return "", fmt.Errorf("expected 64-character sha256 digest")
	}
	if _, err := hex.DecodeString(value); err != nil {
		return "", fmt.Errorf("invalid sha256 digest")
	}
	return value, nil
}

// VerifySQLiteBackup proves the backup is readable, passes quick_check, has no
// foreign-key violations, and records its streaming SHA-256 and size.
func VerifySQLiteBackup(ctx context.Context, path string) (BackupVerification, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return BackupVerification{}, fmt.Errorf("sqlite backup path required")
	}
	info, err := os.Stat(path)
	if err != nil {
		return BackupVerification{}, fmt.Errorf("stat sqlite backup: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return BackupVerification{}, fmt.Errorf("sqlite backup must be a non-empty regular file")
	}
	digest, err := HashFileSHA256(path)
	if err != nil {
		return BackupVerification{}, fmt.Errorf("hash sqlite backup: %w", err)
	}
	dsn := sqliteReadOnlyDSN(path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return BackupVerification{}, fmt.Errorf("open sqlite backup: %w", err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	rows, err := db.QueryContext(ctx, "PRAGMA quick_check")
	if err != nil {
		return BackupVerification{}, fmt.Errorf("sqlite quick_check: %w", err)
	}
	results := make([]string, 0, 2)
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			_ = rows.Close()
			return BackupVerification{}, fmt.Errorf("read sqlite quick_check: %w", err)
		}
		results = append(results, value)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return BackupVerification{}, fmt.Errorf("sqlite quick_check: %w", err)
	}
	_ = rows.Close()
	if len(results) != 1 || results[0] != "ok" {
		return BackupVerification{}, fmt.Errorf("sqlite quick_check failed: %s", strings.Join(results, "; "))
	}

	fkRows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return BackupVerification{}, fmt.Errorf("sqlite foreign_key_check: %w", err)
	}
	violation := fkRows.Next()
	if err := fkRows.Err(); err != nil {
		_ = fkRows.Close()
		return BackupVerification{}, fmt.Errorf("sqlite foreign_key_check: %w", err)
	}
	_ = fkRows.Close()
	if violation {
		return BackupVerification{}, fmt.Errorf("sqlite backup has foreign key violations")
	}

	var schemaCount int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type IN ('table','index','view','trigger')").Scan(&schemaCount); err != nil {
		return BackupVerification{}, fmt.Errorf("read sqlite backup schema: %w", err)
	}
	if schemaCount == 0 {
		return BackupVerification{}, fmt.Errorf("sqlite backup contains no schema")
	}
	return BackupVerification{Path: path, SHA256: digest, Size: info.Size(), QuickCheck: "ok"}, nil
}

func sqliteReadOnlyDSN(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		absolute = path
	}
	slashed := filepath.ToSlash(absolute)
	slashed = strings.TrimPrefix(slashed, "/")
	uri := url.URL{Scheme: "file", Path: "/" + slashed}
	return uri.String() + "?mode=ro&immutable=1"
}
