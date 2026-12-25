package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const sqliteEncryptedBackupSuffix = ".db.enc"

var sqliteEncryptedBackupNamePattern = regexp.MustCompile(`^qoder-[0-9]{8}T[0-9]{6}\.[0-9]{9}Z\.db\.enc$`)

// sqliteBackupEvidence is the verified SHA-256 / quick_check evidence produced
// before any schema migration mutates an existing database.
type sqliteBackupEvidence struct {
	Path       string
	Name       string
	SHA256     string
	QuickCheck string
	Size       int64
	VerifiedAt time.Time
	Encrypted  bool
}

// createSchemaMigrationBackup snapshots an existing database before pending
// migrations. When an external keyring is installed, the snapshot is encrypted
// with AES-256-GCM using the keyring's active key and bound to the database
// path and migration purpose; no plaintext SQLite file is retained. Legacy
// stores opened without a keyring keep a verified 0600 plaintext backup so
// existing tests and tools continue to work.
func (s *Store) createSchemaMigrationBackup(ctx context.Context, dir string, keep int) (sqliteBackupEvidence, error) {
	if s == nil || s.db == nil {
		return sqliteBackupEvidence{}, fmt.Errorf("sqlite store unavailable")
	}
	dir = filepath.Clean(strings.TrimSpace(dir))
	if dir == "" || dir == "." {
		return sqliteBackupEvidence{}, fmt.Errorf("schema migration backup directory required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return sqliteBackupEvidence{}, fmt.Errorf("create schema migration backup directory: %w", err)
	}
	now := time.Now().UTC()
	stem := "qoder-" + now.Format("20060102T150405.000000000Z") + ".db"
	encrypted := s.secrets != nil
	name := stem
	publishedName := stem + ".tmp"
	if encrypted {
		name = stem + ".enc"
		publishedName = stem + ".enc.tmp"
	}
	tempPath := filepath.Join(dir, publishedName)
	_ = os.Remove(tempPath)
	published := false
	defer func() {
		if !published {
			_ = os.Remove(tempPath)
		}
	}()

	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", tempPath); err != nil {
		return sqliteBackupEvidence{}, fmt.Errorf("snapshot sqlite before schema migration: %w", err)
	}
	if err := os.Chmod(tempPath, 0o600); err != nil {
		return sqliteBackupEvidence{}, fmt.Errorf("secure schema migration backup: %w", err)
	}
	if encrypted {
		if err := encryptSQLiteBackupInPlace(tempPath, s.secrets, schemaMigrationBackupPurpose(s.path)); err != nil {
			return sqliteBackupEvidence{}, err
		}
	}
	var verification sqliteBackupVerification
	var err error
	if encrypted {
		verification, err = verifyEncryptedSchemaMigrationBackup(ctx, tempPath, s.secrets, schemaMigrationBackupPurpose(s.path))
	} else {
		verification, err = verifySQLiteQuickCheckDetailed(ctx, tempPath)
	}
	if err != nil {
		return sqliteBackupEvidence{}, fmt.Errorf("verify schema migration backup: %w", err)
	}
	finalPath := filepath.Join(dir, name)
	if err := os.Rename(tempPath, finalPath); err != nil {
		return sqliteBackupEvidence{}, fmt.Errorf("publish schema migration backup: %w", err)
	}
	published = true
	verification.Path = finalPath
	verification.VerifiedAt = time.Now().UTC()
	if keep <= 0 {
		keep = 3
	}
	if err := pruneSchemaMigrationBackups(dir, keep); err != nil {
		return sqliteBackupEvidence{}, err
	}
	return sqliteBackupEvidence{
		Path:       finalPath,
		Name:       name,
		SHA256:     verification.SHA256,
		QuickCheck: verification.QuickCheck,
		Size:       verification.Size,
		VerifiedAt: verification.VerifiedAt,
		Encrypted:  encrypted,
	}, nil
}

func schemaMigrationBackupPurpose(dbPath string) string {
	abs, err := filepath.Abs(strings.TrimSpace(dbPath))
	if err != nil {
		abs = strings.TrimSpace(dbPath)
	}
	abs = strings.ToLower(filepath.ToSlash(abs))
	return fmt.Sprintf("schema-migration-backup:%d:%s", len(abs), abs)
}

const sqliteEncryptedBackupHeader = "CLI2API-SQLITE-BACKUP-V1\n"

func encryptSQLiteBackupInPlace(path string, keyring interface {
	Seal(purpose string, plaintext []byte) (string, error)
}, purpose string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read sqlite snapshot: %w", err)
	}
	defer func() {
		for i := range raw {
			raw[i] = 0
		}
	}()
	sealed, err := sealSQLiteBackup(keyring, purpose, raw)
	if err != nil {
		return err
	}
	tmp := path + ".encrypting"
	if err := os.WriteFile(tmp, []byte(sealed), 0o600); err != nil {
		return fmt.Errorf("write encrypted sqlite backup: %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("secure encrypted sqlite backup: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace plaintext sqlite snapshot: %w", err)
	}
	return nil
}

// sealSQLiteBackup encrypts the exact SQLite file bytes with a fresh 256-bit
// content key. The content key is wrapped by the external keyring under a
// purpose bound to the database path so a backup cannot be replayed against a
// different database.
func sealSQLiteBackup(keyring interface {
	Seal(purpose string, plaintext []byte) (string, error)
}, purpose string, plaintext []byte) (string, error) {
	contentKey := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, contentKey); err != nil {
		return "", fmt.Errorf("generate sqlite backup key: %w", err)
	}
	defer func() {
		for i := range contentKey {
			contentKey[i] = 0
		}
	}()
	block, err := aes.NewCipher(contentKey)
	if err != nil {
		return "", fmt.Errorf("encrypt sqlite backup: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("encrypt sqlite backup: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("encrypt sqlite backup: %w", err)
	}
	sum := sha256.Sum256(plaintext)
	// AAD binds the wrapped content key to the exact ciphertext so an attacker
	// cannot swap the encrypted body and key between backups.
	wrapped, err := keyring.Seal(purpose, append([]byte(nil), contentKey...))
	if err != nil {
		return "", fmt.Errorf("wrap sqlite backup key: %w", err)
	}
	gcmAAD := []byte(fmt.Sprintf("cli2api-sqlite-backup:%d:%s", len(wrapped), wrapped))
	ciphertext := gcm.Seal(nil, nonce, plaintext, gcmAAD)
	payload := append(nonce, ciphertext...)
	return sqliteEncryptedBackupHeader + wrapped + "\n" + base64.RawURLEncoding.EncodeToString(payload) + "\n" +
		base64.RawURLEncoding.EncodeToString(sum[:]) + "\n", nil
}

// openSQLiteBackup decrypts an encrypted backup to a verified temporary SQLite
// file for legacy recovery paths. The caller must remove the returned path.
//
//lint:ignore U1000 Retained for legacy encrypted-backup recovery tooling.
func openSQLiteBackup(path string, keyring interface {
	Open(purpose string, payload string) ([]byte, error)
}, purpose string) (string, error) {
	encoded, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSuffix(string(encoded), "\n"), "\n")
	if len(lines) != 4 || lines[0] != strings.TrimSuffix(sqliteEncryptedBackupHeader, "\n") {
		return "", fmt.Errorf("invalid encrypted sqlite backup header")
	}
	contentKey, err := keyring.Open(purpose, lines[1])
	if err != nil || len(contentKey) != 32 {
		return "", fmt.Errorf("unwrap sqlite backup key: %w", err)
	}
	defer func() {
		for i := range contentKey {
			contentKey[i] = 0
		}
	}()
	payload, err := base64.RawURLEncoding.DecodeString(lines[2])
	if err != nil {
		return "", fmt.Errorf("decode encrypted sqlite backup: %w", err)
	}
	wantDigest, err := base64.RawURLEncoding.DecodeString(lines[3])
	if err != nil || len(wantDigest) != sha256.Size {
		return "", fmt.Errorf("decode encrypted sqlite backup digest: %w", err)
	}
	block, err := aes.NewCipher(contentKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(payload) < gcm.NonceSize()+gcm.Overhead() {
		return "", errors.New("encrypted sqlite backup truncated")
	}
	gcmAAD := []byte(fmt.Sprintf("cli2api-sqlite-backup:%d:%s", len(lines[1]), lines[1]))
	plaintext, err := gcm.Open(nil, payload[:gcm.NonceSize()], payload[gcm.NonceSize():], gcmAAD)
	if err != nil {
		return "", fmt.Errorf("decrypt sqlite backup: %w", err)
	}
	sum := sha256.Sum256(plaintext)
	if string(sum[:]) != string(wantDigest) {
		for i := range plaintext {
			plaintext[i] = 0
		}
		return "", errors.New("encrypted sqlite backup digest mismatch")
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".sqlite-backup-restore-*")
	if err != nil {
		for i := range plaintext {
			plaintext[i] = 0
		}
		return "", err
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if _, err := tmp.Write(plaintext); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	for i := range plaintext {
		plaintext[i] = 0
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return tmpPath, nil
}

func pruneSchemaMigrationBackups(dir string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("list schema migration backups: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if isDeployCutoverResidue(name) && !sqliteEncryptedBackupNamePattern.MatchString(name) {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("prune deploy residue %s: %w", name, err)
			}
			continue
		}
		if !sqliteBackupNamePattern.MatchString(name) && !sqliteEncryptedBackupNamePattern.MatchString(name) {
			continue
		}
		names = append(names, name)
	}
	// Encrypted and plaintext backups share the same timestamp prefix; sort by
	// name so the newest snapshot survives regardless of format.
	sort.Slice(names, func(i, j int) bool { return strings.Compare(names[i], names[j]) > 0 })
	for _, name := range names[min(keep, len(names)):] {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("prune schema migration backup %s: %w", name, err)
		}
	}
	return nil
}

// verifySQLiteBackupDetailed verifies encrypted schema-migration backups by
// decrypting them into a temporary SQLite file, then extending the evidence
// with the exact ciphertext digest. The temporary file is always removed.
func verifyEncryptedSchemaMigrationBackup(ctx context.Context, path string, keyring interface {
	Open(purpose string, payload string) ([]byte, error)
}, purpose string) (sqliteBackupVerification, error) {
	plainPath, err := decryptSchemaMigrationBackup(path, keyring, purpose)
	if err != nil {
		return sqliteBackupVerification{}, err
	}
	defer os.Remove(plainPath)
	verification, err := verifySQLiteQuickCheckDetailed(ctx, plainPath)
	if err != nil {
		return sqliteBackupVerification{}, err
	}
	digest, err := hashFileSHA256(path)
	if err != nil {
		return sqliteBackupVerification{}, fmt.Errorf("hash encrypted sqlite backup: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return sqliteBackupVerification{}, err
	}
	verification.Path = path
	verification.SHA256 = digest
	verification.Size = info.Size()
	return verification, nil
}

// decryptSchemaMigrationBackup decrypts an AES-GCM encrypted SQLite snapshot
// into a temporary 0600 file. The caller must remove the returned path.
func decryptSchemaMigrationBackup(path string, keyring interface {
	Open(purpose string, payload string) ([]byte, error)
}, purpose string) (string, error) {
	encoded, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSuffix(string(encoded), "\n"), "\n")
	if len(lines) != 4 || lines[0] != strings.TrimSuffix(sqliteEncryptedBackupHeader, "\n") {
		return "", fmt.Errorf("invalid encrypted sqlite backup header")
	}
	contentKey, err := keyring.Open(purpose, lines[1])
	if err != nil || len(contentKey) != 32 {
		return "", fmt.Errorf("unwrap sqlite backup key: %w", err)
	}
	defer func() {
		for i := range contentKey {
			contentKey[i] = 0
		}
	}()
	payload, err := base64.RawURLEncoding.DecodeString(lines[2])
	if err != nil {
		return "", fmt.Errorf("decode encrypted sqlite backup: %w", err)
	}
	wantDigest, err := base64.RawURLEncoding.DecodeString(lines[3])
	if err != nil || len(wantDigest) != sha256.Size {
		return "", fmt.Errorf("decode encrypted sqlite backup digest: %w", err)
	}
	block, err := aes.NewCipher(contentKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(payload) < gcm.NonceSize()+gcm.Overhead() {
		return "", errors.New("encrypted sqlite backup truncated")
	}
	aad := []byte(fmt.Sprintf("cli2api-sqlite-backup:%d:%s", len(lines[1]), lines[1]))
	plaintext, err := gcm.Open(nil, payload[:gcm.NonceSize()], payload[gcm.NonceSize():], aad)
	if err != nil {
		return "", fmt.Errorf("decrypt sqlite backup: %w", err)
	}
	sum := sha256.Sum256(plaintext)
	if string(sum[:]) != string(wantDigest) {
		for i := range plaintext {
			plaintext[i] = 0
		}
		return "", errors.New("encrypted sqlite backup digest mismatch")
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".sqlite-backup-decrypt-*")
	if err != nil {
		for i := range plaintext {
			plaintext[i] = 0
		}
		return "", err
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		for i := range plaintext {
			plaintext[i] = 0
		}
		return "", err
	}
	if _, err := tmp.Write(plaintext); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		for i := range plaintext {
			plaintext[i] = 0
		}
		return "", err
	}
	for i := range plaintext {
		plaintext[i] = 0
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return tmpPath, nil
}

// verifySQLiteQuickCheckDetailed verifies a pre-migration snapshot without the
// foreign_key_check gate. Legacy operator databases can contain historical
// FK violations; quick_check plus SHA-256 and schema-readability are the
// required structural evidence before migrations mutate the file.
func verifySQLiteQuickCheckDetailed(ctx context.Context, path string) (sqliteBackupVerification, error) {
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
	if err := sqliteQuickCheck(ctx, db); err != nil {
		return sqliteBackupVerification{}, err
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

// verifySchemaMigrationBackupEvidence re-verifies the exact published backup
// bytes using the format-appropriate checker.
func verifySchemaMigrationBackupEvidence(ctx context.Context, evidence sqliteBackupEvidence, keyring interface {
	Open(purpose string, payload string) ([]byte, error)
}, purpose string) (sqliteBackupVerification, error) {
	if evidence.Encrypted {
		return verifyEncryptedSchemaMigrationBackup(ctx, evidence.Path, keyring, purpose)
	}
	return verifySQLiteQuickCheckDetailed(ctx, evidence.Path)
}
