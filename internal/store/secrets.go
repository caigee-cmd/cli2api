package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/secrets"
	"github.com/caigee-cmd/cli2api/internal/update"
)

const (
	secretPurposeAppSecret         = "app-secret:"
	secretPurposeAccountCredential = "account-credential:"
	secretPurposeCredentialPayload = "credential-payload:"
	secretPurposeAPIKey            = "api-key-secret"
)

// Purpose builders length-prefix every variable component so category,
// account id, format, and any future identity field cannot collide through
// delimiters embedded in user- or provider-controlled strings.
func appSecretPurpose(name string) string {
	return fmt.Sprintf("%s%d:%s", secretPurposeAppSecret, len(name), name)
}

func accountCredentialPurpose(accountID string) string {
	return fmt.Sprintf("%s%d:%s", secretPurposeAccountCredential, len(accountID), accountID)
}

func credentialPayloadPurpose(accountID, format string) string {
	return fmt.Sprintf("%s%d:%s:%d:%s", secretPurposeCredentialPayload, len(accountID), accountID, len(format), format)
}

const (
	secretMigrationMetadataFilename = "049_secret_migration_backup.sql"
	secretMigrationMetadataSQL      = `
ALTER TABLE secret_migration_state ADD COLUMN backup_path TEXT NOT NULL DEFAULT '';
ALTER TABLE secret_migration_state ADD COLUMN backup_sha256 TEXT NOT NULL DEFAULT '';
ALTER TABLE secret_migration_state ADD COLUMN backup_quick_check TEXT NOT NULL DEFAULT '';
ALTER TABLE secret_migration_state ADD COLUMN backup_verified_at TEXT NOT NULL DEFAULT '';
ALTER TABLE secret_migration_state ADD COLUMN min_compatible_version TEXT NOT NULL DEFAULT '';`
	// secretEnvelopeMinCompatibleVersion is the credential-format floor written
	// by migration. A rollback target that cannot read v2 envelopes must be
	// rejected by the updater; this marker is the authoritative store fact.
	secretEnvelopeMinCompatibleVersion = update.CredentialEnvelopeV2
)

type secretMigrationRecord struct {
	Completed            bool
	MasterKeyID          string
	CompletedAt          string
	BackupPath           string
	BackupSHA256         string
	BackupQuickCheck     string
	BackupVerifiedAt     string
	MinCompatibleVersion string
}

type secretMigrationBackup struct {
	Path       string
	SHA256     string
	QuickCheck string
	VerifiedAt time.Time
}

// OpenStoreWithSecrets opens SQLite, installs the external keyring, creates a
// verified backup when needed, and migrates every legacy plaintext/v1 field
// before returning. Any failure closes the store and is returned to the
// caller; process startup must not continue without encrypted credentials.
func OpenStoreWithSecrets(ctx context.Context, path string, keyring *secrets.Keyring, backupDir string) (*Store, error) {
	if keyring == nil {
		return nil, fmt.Errorf("secret keyring required")
	}
	if err := secureSQLiteDataDirectory(path); err != nil {
		return nil, fmt.Errorf("secure sqlite data directory: %w", err)
	}
	store, err := openStore(path, keyring)
	if err != nil {
		return nil, err
	}
	store.schemaBackupDir = backupDir
	if err := store.MigrateSecrets(ctx, backupDir); err != nil {
		store.Close()
		return nil, err
	}
	return store, nil
}

// MigrateSecrets performs the one-time plaintext/v1 -> v2 migration and
// re-encrypts existing ciphertexts to the active master key when the keyring
// has been rotated. A marker row is written only inside the same transaction
// as the data rewrite. On later boots the marker causes a full decryptability
// check; when the marker key id differs from the active key id (or a row still
// references a rotation key) the store first writes a verified backup and then
// rewraps every ciphertext to the active key in one transaction.
func (s *Store) MigrateSecrets(ctx context.Context, backupDir string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("sqlite store unavailable")
	}
	if s.secrets == nil {
		return fmt.Errorf("secret keyring required")
	}
	record, err := s.loadSecretMigrationRecord(ctx)
	if err != nil {
		return err
	}
	activeKeyID := s.secrets.ActiveKeyID()
	if record.Completed {
		if err := validateSecretMigrationRecord(record); err != nil {
			return fmt.Errorf("validate secret migration state: %w", err)
		}
		if err := s.verifyRecordedSecretMigrationBackup(ctx, record); err != nil {
			return fmt.Errorf("re-verify secret migration backup evidence: %w", err)
		}
		// A completed marker proves a previous rewrite committed. Verify every
		// row decrypts with the loaded keyring before deciding whether a rewrap
		// is needed; a missing rotation key or a corrupt row must fail closed.
		if err := s.verifyEncryptedSecrets(ctx); err != nil {
			return fmt.Errorf("verify encrypted secrets: %w", err)
		}
		if strings.TrimSpace(record.MasterKeyID) == activeKeyID {
			// Rewrap is only needed when a ciphertext still references a
			// rotation key (for example after an upgrade from a build that
			// preserved old envelopes). If everything already uses the active
			// key, startup stays read-only and idempotent.
			if err := s.verifySecretsUseActiveKey(ctx, activeKeyID); err == nil {
				return nil
			}
		}
		backup, err := s.createSecretMigrationBackup(ctx, backupDir)
		if err != nil {
			return err
		}
		if err := s.rewrapSecrets(ctx, backup); err != nil {
			return err
		}
		if err := s.compactLegacySecretMigration(ctx); err != nil {
			return s.failSecretMigrationVerification(ctx, backup, "compact rewrapped sqlite database", err)
		}
		if err := s.verifyEncryptedSecrets(ctx); err != nil {
			return s.failSecretMigrationVerification(ctx, backup, "verify rewrapped secrets after key rotation", err)
		}
		if err := s.verifySecretsUseActiveKey(ctx, activeKeyID); err != nil {
			return s.failSecretMigrationVerification(ctx, backup, "verify active key after key rotation", err)
		}
		return nil
	}
	backup, err := s.createSecretMigrationBackup(ctx, backupDir)
	if err != nil {
		return err
	}
	if err := s.migrateLegacySecrets(ctx, backup); err != nil {
		return err
	}
	if err := s.compactLegacySecretMigration(ctx); err != nil {
		return s.failSecretMigrationVerification(ctx, backup, "compact migrated sqlite database", err)
	}
	// migrateLegacySecrets verifies every row inside its transaction with the
	// active key before commit, and compactLegacySecretMigration reloads via
	// VACUUM. Re-run the full decryptability check after compaction to protect
	// against a corrupted copy or storage fault.
	if err := s.verifyEncryptedSecrets(ctx); err != nil {
		return s.failSecretMigrationVerification(ctx, backup, "verify encrypted secrets after migration", err)
	}
	return nil
}

// compactLegacySecretMigration removes plaintext pages left in the live
// SQLite file/WAL after legacy rows are overwritten. The pre-migration backup
// remains intact for recovery; the serving database must not retain old
// plaintext bytes in free pages or WAL frames.
func (s *Store) compactLegacySecretMigration(ctx context.Context) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("sqlite store unavailable")
	}
	if _, err := s.db.ExecContext(ctx, `PRAGMA secure_delete = ON`); err != nil {
		return fmt.Errorf("enable sqlite secure_delete: %w", err)
	}
	if s.readDB != nil && s.readDB != s.db {
		if err := s.readDB.Close(); err != nil {
			return fmt.Errorf("close sqlite readers before compact: %w", err)
		}
		s.readDB = nil
	}
	if _, err := s.db.ExecContext(ctx, `VACUUM`); err != nil {
		return fmt.Errorf("vacuum migrated sqlite database: %w", err)
	}
	var busy, logFrames, checkpointed int
	if err := s.db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return fmt.Errorf("truncate migrated sqlite WAL: %w", err)
	}
	if busy != 0 {
		return fmt.Errorf("truncate migrated sqlite WAL: checkpoint busy")
	}
	if err := s.reopenReadPool(ctx); err != nil {
		return err
	}
	return nil
}

func (s *Store) reopenReadPool(ctx context.Context) error {
	if strings.TrimSpace(s.path) != "" {
		readDB, err := sql.Open("sqlite", sqliteReadDSN(s.path))
		if err != nil {
			return fmt.Errorf("reopen sqlite readers after compact: %w", err)
		}
		readDB.SetMaxOpenConns(sqliteReadConns)
		readDB.SetMaxIdleConns(sqliteReadConns)
		if err := readDB.PingContext(ctx); err != nil {
			_ = readDB.Close()
			return fmt.Errorf("ping sqlite readers after compact: %w", err)
		}
		s.readDB = readDB
	}
	return nil
}

func validateSecretMigrationRecord(record secretMigrationRecord) error {
	if err := update.ValidateCredentialMigrationState(update.CredentialMigrationState{
		Completed:            record.Completed,
		MasterKeyID:          record.MasterKeyID,
		BackupSHA256:         record.BackupSHA256,
		BackupQuickCheck:     record.BackupQuickCheck,
		BackupVerifiedAt:     record.BackupVerifiedAt,
		MinCompatibleVersion: record.MinCompatibleVersion,
	}); err != nil {
		return fmt.Errorf("validate credential migration: %w", err)
	}
	if parseTime(strings.TrimSpace(record.BackupVerifiedAt)).IsZero() {
		return fmt.Errorf("backup verified_at missing or malformed")
	}
	return nil
}

func (s *Store) failSecretMigrationVerification(ctx context.Context, backup secretMigrationBackup, stage string, verifyErr error) error {
	restoreErr := s.restoreSecretMigrationBackup(ctx, backup)
	if restoreErr != nil {
		return fmt.Errorf("%s (backup: %s, restore failed: %v): %w", stage, backup.Path, restoreErr, verifyErr)
	}
	return fmt.Errorf("%s (restored backup: %s): %w", stage, backup.Path, verifyErr)
}

func (s *Store) createSecretMigrationBackup(ctx context.Context, backupDir string) (secretMigrationBackup, error) {
	backupDir = strings.TrimSpace(backupDir)
	if backupDir == "" {
		return secretMigrationBackup{}, fmt.Errorf("backup directory required before secret migration")
	}
	backupDir = filepath.Clean(backupDir)
	// Snapshot via the encrypted schema-backup path so plaintext legacy secrets
	// never persist in a .db file on disk. quick_check is run on a temporary
	// decrypted copy that is removed immediately after verification.
	evidence, err := s.createSchemaMigrationBackup(ctx, backupDir, 3)
	if err != nil {
		return secretMigrationBackup{}, fmt.Errorf("backup before secret migration (directory %s): %w", backupDir, err)
	}
	return secretMigrationBackup{
		Path: evidence.Path, SHA256: evidence.SHA256, QuickCheck: evidence.QuickCheck, VerifiedAt: evidence.VerifiedAt,
	}, nil
}

// verifyRecordedSecretMigrationBackup checks the durable evidence recorded in
// secret_migration_state on every startup. A missing backup file, hash
// mismatch, or failed quick_check fails closed instead of trusting stale
// metadata. Legacy plaintext pre-migration backups are converted to encrypted
// snapshots in place after verification so future backups never leave a
// plaintext SQLite copy on disk.
func (s *Store) verifyRecordedSecretMigrationBackup(ctx context.Context, record secretMigrationRecord) error {
	if strings.TrimSpace(record.BackupPath) == "" {
		return fmt.Errorf("migration backup_path missing")
	}
	digest, err := hashFileSHA256(record.BackupPath)
	if err != nil {
		return fmt.Errorf("hash migration backup: %w", err)
	}
	if !strings.EqualFold(digest, strings.TrimSpace(record.BackupSHA256)) {
		return fmt.Errorf("migration backup sha256 mismatch")
	}
	if strings.HasSuffix(record.BackupPath, sqliteEncryptedBackupSuffix) {
		// The backup may have been encrypted under a previous active key before
		// a rotation; Open through keyring's decrypt-only rotation keys still
		// unwraps its content key.
		verified, err := verifyEncryptedSchemaMigrationBackup(ctx, record.BackupPath, s.secrets, schemaMigrationBackupPurpose(s.path))
		if err != nil {
			return err
		}
		if !strings.EqualFold(verified.SHA256, record.BackupSHA256) || verified.QuickCheck != "ok" {
			return fmt.Errorf("encrypted migration backup verification mismatch")
		}
		return nil
	}
	verified, err := verifySQLiteQuickCheckDetailed(ctx, record.BackupPath)
	if err != nil {
		return err
	}
	if !strings.EqualFold(verified.SHA256, record.BackupSHA256) || verified.QuickCheck != "ok" {
		return fmt.Errorf("migration backup verification mismatch")
	}
	// Upgrade a legacy plaintext evidence snapshot to ciphertext without
	// leaving the unencrypted file behind. Refuse replacement when another
	// database already occupies the target path.
	encryptedPath := record.BackupPath + ".enc"
	if _, err := os.Stat(encryptedPath); err == nil {
		return fmt.Errorf("encrypted migration backup path collision: %s", encryptedPath)
	}
	if err := os.Rename(record.BackupPath, encryptedPath); err != nil {
		return fmt.Errorf("archive legacy plaintext migration backup: %w", err)
	}
	if err := encryptSQLiteBackupInPlace(encryptedPath, s.secrets, schemaMigrationBackupPurpose(s.path)); err != nil {
		_ = os.Remove(encryptedPath)
		return fmt.Errorf("encrypt legacy migration backup: %w", err)
	}
	encryptedDigest, err := hashFileSHA256(encryptedPath)
	if err != nil {
		return fmt.Errorf("hash encrypted migration backup: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE secret_migration_state SET backup_path = ?, backup_sha256 = ? WHERE id = 1`, encryptedPath, encryptedDigest); err != nil {
		return fmt.Errorf("update encrypted migration backup path: %w", err)
	}
	return nil
}

// CredentialMigrationState returns the read-only credential-envelope migration
// evidence recorded in SQLite. It never decrypts secrets or mutates the store.
func (s *Store) CredentialMigrationState(ctx context.Context) (CredentialMigrationState, error) {
	if s == nil || s.db == nil {
		return CredentialMigrationState{}, fmt.Errorf("sqlite store unavailable")
	}
	record, err := s.loadSecretMigrationRecord(ctx)
	if err != nil {
		return CredentialMigrationState{}, err
	}
	return CredentialMigrationState{
		Completed:            record.Completed,
		MasterKeyID:          record.MasterKeyID,
		CompletedAt:          record.CompletedAt,
		BackupSHA256:         record.BackupSHA256,
		BackupQuickCheck:     record.BackupQuickCheck,
		BackupVerifiedAt:     record.BackupVerifiedAt,
		MinCompatibleVersion: record.MinCompatibleVersion,
	}, nil
}

func (s *Store) secretMigrationMarker(ctx context.Context) (bool, string, error) {
	record, err := s.loadSecretMigrationRecord(ctx)
	if err != nil {
		return false, "", err
	}
	return record.Completed, record.MasterKeyID, nil
}

func (s *Store) loadSecretMigrationRecord(ctx context.Context) (secretMigrationRecord, error) {
	var record secretMigrationRecord
	err := s.db.QueryRowContext(ctx, `
SELECT master_key_id, completed_at, backup_path, backup_sha256, backup_quick_check, backup_verified_at, min_compatible_version
FROM secret_migration_state WHERE id = 1`).Scan(
		&record.MasterKeyID, &record.CompletedAt, &record.BackupPath, &record.BackupSHA256,
		&record.BackupQuickCheck, &record.BackupVerifiedAt, &record.MinCompatibleVersion,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return secretMigrationRecord{}, nil
	}
	if err != nil {
		return secretMigrationRecord{}, fmt.Errorf("read secret migration state: %w", err)
	}
	record.Completed = strings.TrimSpace(record.CompletedAt) != ""
	return record, nil
}

func ensureSecretMigrationMetadataColumns(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(secret_migration_state)`)
	if err != nil {
		return err
	}
	existing := map[string]bool{}
	for rows.Next() {
		var (
			cid        int
			name       string
			typ        string
			notNull    int
			defaultV   any
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultV, &primaryKey); err != nil {
			rows.Close()
			return err
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(existing) == 0 {
		return fmt.Errorf("secret_migration_state table missing")
	}
	columns := []struct {
		name       string
		definition string
	}{
		{name: "backup_path", definition: "backup_path TEXT NOT NULL DEFAULT ''"},
		{name: "backup_sha256", definition: "backup_sha256 TEXT NOT NULL DEFAULT ''"},
		{name: "backup_quick_check", definition: "backup_quick_check TEXT NOT NULL DEFAULT ''"},
		{name: "backup_verified_at", definition: "backup_verified_at TEXT NOT NULL DEFAULT ''"},
		{name: "min_compatible_version", definition: "min_compatible_version TEXT NOT NULL DEFAULT ''"},
	}
	for _, column := range columns {
		if existing[column.name] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE secret_migration_state ADD COLUMN `+column.definition); err != nil {
			return err
		}
	}
	return nil
}

// restoreSecretMigrationBackup replaces the live database with a previously
// verified pre-migration snapshot and reopens both SQLite pools. It is only
// called after a committed rewrite fails post-commit verification; failures
// before commit are rolled back by SQLite itself.
func (s *Store) restoreSecretMigrationBackup(ctx context.Context, backup secretMigrationBackup) error {
	if s == nil {
		return fmt.Errorf("sqlite store unavailable")
	}
	if strings.TrimSpace(s.path) == "" {
		return fmt.Errorf("sqlite path unavailable for restore")
	}
	var encryptedKey string
	if s.secrets != nil && strings.HasSuffix(backup.Path, sqliteEncryptedBackupSuffix) {
		encryptedKey = backup.Path
	}
	verify := verifySQLiteBackupDetailed
	if encryptedKey != "" {
		verify = func(ctx context.Context, path string) (sqliteBackupVerification, error) {
			return verifyEncryptedSchemaMigrationBackup(ctx, path, s.secrets, schemaMigrationBackupPurpose(s.path))
		}
	}
	verification, err := verify(ctx, backup.Path)
	if err != nil {
		return fmt.Errorf("verify restore backup: %w", err)
	}
	if backup.SHA256 != "" && verification.SHA256 != backup.SHA256 {
		return fmt.Errorf("restore backup sha256 mismatch: got %s want %s", verification.SHA256, backup.SHA256)
	}

	if s.readDB != nil && s.readDB != s.db {
		if err := s.readDB.Close(); err != nil {
			return fmt.Errorf("close sqlite readers before restore: %w", err)
		}
	}
	if s.db != nil {
		if err := s.db.Close(); err != nil {
			return fmt.Errorf("close sqlite writer before restore: %w", err)
		}
	}
	s.db = nil
	s.readDB = nil

	sourcePath := backup.Path
	var temporary string
	if encryptedKey != "" {
		temporary, err = decryptSchemaMigrationBackup(encryptedKey, s.secrets, schemaMigrationBackupPurpose(s.path))
		if err != nil {
			return fmt.Errorf("decrypt restore backup: %w", err)
		}
		defer os.Remove(temporary)
		sourcePath = temporary
	}
	source, err := os.Open(sourcePath)
	if err != nil {
		return fmt.Errorf("open restore backup: %w", err)
	}
	temp, err := os.CreateTemp(filepath.Dir(s.path), ".qoder-restore-*.tmp")
	if err != nil {
		_ = source.Close()
		return fmt.Errorf("create restore temp file: %w", err)
	}
	tempPath := temp.Name()
	published := false
	defer func() {
		_ = source.Close()
		if !published {
			_ = temp.Close()
			_ = os.Remove(tempPath)
		}
	}()
	if _, err := io.Copy(temp, source); err != nil {
		return fmt.Errorf("copy restore backup: %w", err)
	}
	if err := temp.Sync(); err != nil {
		return fmt.Errorf("sync restore backup: %w", err)
	}
	if err := temp.Chmod(0o600); err != nil {
		return fmt.Errorf("secure restore backup: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close restore temp file: %w", err)
	}
	if err := source.Close(); err != nil {
		return fmt.Errorf("close restore source: %w", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(s.path + suffix); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove sqlite sidecar %s: %w", suffix, err)
		}
	}
	if err := os.Rename(tempPath, s.path); err != nil {
		// Windows cannot rename over an existing file. The verified backup is
		// still on disk, so removing the target before the second rename is
		// recoverable and keeps startup fail-closed on any remaining error.
		if removeErr := os.Remove(s.path); removeErr != nil && !os.IsNotExist(removeErr) {
			return fmt.Errorf("replace sqlite database: %w", err)
		}
		if renameErr := os.Rename(tempPath, s.path); renameErr != nil {
			return fmt.Errorf("publish restored sqlite database: %w", renameErr)
		}
	}
	published = true

	db, err := sql.Open("sqlite", sqliteDSN(s.path))
	if err != nil {
		return fmt.Errorf("reopen restored sqlite writer: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return fmt.Errorf("ping restored sqlite writer: %w", err)
	}
	readDB, err := sql.Open("sqlite", sqliteReadDSN(s.path))
	if err != nil {
		_ = db.Close()
		return fmt.Errorf("reopen restored sqlite readers: %w", err)
	}
	readDB.SetMaxOpenConns(sqliteReadConns)
	readDB.SetMaxIdleConns(sqliteReadConns)
	if err := readDB.PingContext(ctx); err != nil {
		_ = readDB.Close()
		_ = db.Close()
		return fmt.Errorf("ping restored sqlite readers: %w", err)
	}
	s.db = db
	s.readDB = readDB
	return nil
}

func readLegacyAPIKeyMaster(ctx context.Context, tx *sql.Tx) (string, error) {
	var value string
	err := tx.QueryRowContext(ctx, `SELECT value FROM app_secrets WHERE name = 'api_key_encryption_key'`).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read legacy api key encryption key: %w", err)
	}
	return strings.TrimSpace(value), nil
}

func (s *Store) migrateLegacySecrets(ctx context.Context, backup secretMigrationBackup) error {
	backupPath := backup.Path
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin secret migration (backup: %s): %w", backupPath, err)
	}
	defer tx.Rollback()

	legacyAPIKeyMaster, err := readLegacyAPIKeyMaster(ctx, tx)
	if err != nil {
		return fmt.Errorf("read legacy api key master (backup: %s): %w", backupPath, err)
	}
	if err := migrateAppSecrets(ctx, tx, s.secrets); err != nil {
		return fmt.Errorf("migrate app secrets (backup: %s): %w", backupPath, err)
	}
	if err := migrateAccountCredentials(ctx, tx, s.secrets); err != nil {
		return fmt.Errorf("migrate account credentials (backup: %s): %w", backupPath, err)
	}
	if err := migrateCredentialPayloads(ctx, tx, s.secrets); err != nil {
		return fmt.Errorf("migrate credential payloads (backup: %s): %w", backupPath, err)
	}
	if err := migrateAPIKeyCiphertexts(ctx, tx, s.secrets, legacyAPIKeyMaster); err != nil {
		return fmt.Errorf("migrate api key ciphertexts (backup: %s): %w", backupPath, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM app_secrets WHERE name = 'api_key_encryption_key'`); err != nil {
		return fmt.Errorf("remove legacy api key encryption key (backup: %s): %w", backupPath, err)
	}
	if err := verifySecretsWith(ctx, tx, s.secrets, s.secrets.ActiveKeyID()); err != nil {
		return fmt.Errorf("verify migrated secrets (backup: %s): %w", backupPath, err)
	}
	if err := recordSecretMigrationTx(ctx, tx, s.secrets, backup); err != nil {
		return fmt.Errorf("record secret migration (backup: %s): %w", backupPath, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit secret migration (backup: %s): %w", backupPath, err)
	}
	return nil
}

func (s *Store) rewrapSecrets(ctx context.Context, backup secretMigrationBackup) error {
	backupPath := backup.Path
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin secret rewrap (backup: %s): %w", backupPath, err)
	}
	defer tx.Rollback()

	if err := rewrapAppSecrets(ctx, tx, s.secrets); err != nil {
		return fmt.Errorf("rewrap app secrets (backup: %s): %w", backupPath, err)
	}
	if err := rewrapAccountCredentials(ctx, tx, s.secrets); err != nil {
		return fmt.Errorf("rewrap account credentials (backup: %s): %w", backupPath, err)
	}
	if err := rewrapCredentialPayloads(ctx, tx, s.secrets); err != nil {
		return fmt.Errorf("rewrap credential payloads (backup: %s): %w", backupPath, err)
	}
	if err := rewrapAPIKeyCiphertexts(ctx, tx, s.secrets); err != nil {
		return fmt.Errorf("rewrap api key ciphertexts (backup: %s): %w", backupPath, err)
	}
	if err := verifySecretsWith(ctx, tx, s.secrets, s.secrets.ActiveKeyID()); err != nil {
		return fmt.Errorf("verify rewrapped secrets (backup: %s): %w", backupPath, err)
	}
	if err := recordSecretMigrationTx(ctx, tx, s.secrets, backup); err != nil {
		return fmt.Errorf("record secret rewrap (backup: %s): %w", backupPath, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit secret rewrap (backup: %s): %w", backupPath, err)
	}
	return nil
}

func recordSecretMigrationTx(ctx context.Context, tx *sql.Tx, keyring *secrets.Keyring, backup secretMigrationBackup) error {
	now := time.Now().UTC()
	verifiedAt := backup.VerifiedAt
	if verifiedAt.IsZero() {
		verifiedAt = now
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO secret_migration_state (
  id, master_key_id, completed_at, backup_path, backup_sha256, backup_quick_check, backup_verified_at, min_compatible_version
) VALUES (1, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
  master_key_id=excluded.master_key_id,
  completed_at=excluded.completed_at,
  backup_path=excluded.backup_path,
  backup_sha256=excluded.backup_sha256,
  backup_quick_check=excluded.backup_quick_check,
  backup_verified_at=excluded.backup_verified_at,
  min_compatible_version=excluded.min_compatible_version`,
		keyring.ActiveKeyID(), formatTime(now), backup.Path, backup.SHA256, backup.QuickCheck,
		formatTime(verifiedAt), secretEnvelopeMinCompatibleVersion)
	return err
}

func migrateAppSecrets(ctx context.Context, tx *sql.Tx, keyring *secrets.Keyring) error {
	rows, err := tx.QueryContext(ctx, `SELECT name, value FROM app_secrets ORDER BY name`)
	if err != nil {
		return fmt.Errorf("list app secrets: %w", err)
	}
	type row struct{ name, value string }
	var values []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.name, &r.value); err != nil {
			rows.Close()
			return fmt.Errorf("scan app secret: %w", err)
		}
		values = append(values, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate app secrets: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range values {
		if r.name == "api_key_encryption_key" {
			continue
		}
		encrypted, err := sealIfNeeded(keyring, appSecretPurpose(r.name), []byte(r.value))
		if err != nil {
			return fmt.Errorf("encrypt app secret %q: %w", r.name, err)
		}
		if encrypted == r.value {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_secrets SET value = ?, updated_at = ? WHERE name = ?`, encrypted, formatTime(time.Now().UTC()), r.name); err != nil {
			return fmt.Errorf("update app secret %q: %w", r.name, err)
		}
	}
	return nil
}

func migrateAccountCredentials(ctx context.Context, tx *sql.Tx, keyring *secrets.Keyring) error {
	rows, err := tx.QueryContext(ctx, `SELECT account_id, user_blob FROM account_credentials`)
	if err != nil {
		return fmt.Errorf("list account credentials: %w", err)
	}
	type row struct {
		accountID string
		blob      []byte
	}
	var values []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.accountID, &r.blob); err != nil {
			rows.Close()
			return fmt.Errorf("scan account credential: %w", err)
		}
		values = append(values, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate account credentials: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range values {
		encrypted, err := sealBytesIfNeeded(keyring, accountCredentialPurpose(r.accountID), r.blob)
		if err != nil {
			return fmt.Errorf("encrypt credential for %q: %w", r.accountID, err)
		}
		if string(encrypted) == string(r.blob) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE account_credentials SET user_blob = ?, updated_at = ? WHERE account_id = ?`, encrypted, formatTime(time.Now().UTC()), r.accountID); err != nil {
			return fmt.Errorf("update credential for %q: %w", r.accountID, err)
		}
	}
	return nil
}

func migrateCredentialPayloads(ctx context.Context, tx *sql.Tx, keyring *secrets.Keyring) error {
	rows, err := tx.QueryContext(ctx, `SELECT account_id, format, payload FROM account_credential_payloads`)
	if err != nil {
		return fmt.Errorf("list credential payloads: %w", err)
	}
	type row struct {
		accountID string
		format    string
		payload   []byte
	}
	var values []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.accountID, &r.format, &r.payload); err != nil {
			rows.Close()
			return fmt.Errorf("scan credential payload: %w", err)
		}
		values = append(values, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate credential payloads: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range values {
		purpose := credentialPayloadPurpose(r.accountID, r.format)
		encrypted, err := sealBytesIfNeeded(keyring, purpose, r.payload)
		if err != nil {
			return fmt.Errorf("encrypt credential payload for %q: %w", r.accountID, err)
		}
		if string(encrypted) == string(r.payload) {
			continue
		}
		// account_credential_payloads is keyed by (account_id, format) in
		// deployments that can hold more than one format per account. Matching
		// only account_id would overwrite every format with the same ciphertext.
		if _, err := tx.ExecContext(ctx, `UPDATE account_credential_payloads SET payload = ?, updated_at = ? WHERE account_id = ? AND format = ?`,
			encrypted, formatTime(time.Now().UTC()), r.accountID, r.format); err != nil {
			return fmt.Errorf("update credential payload for %q: %w", r.accountID, err)
		}
	}
	return nil
}

func migrateAPIKeyCiphertexts(ctx context.Context, tx *sql.Tx, keyring *secrets.Keyring, legacyMaster string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, secret_ciphertext FROM api_keys`)
	if err != nil {
		return fmt.Errorf("list api keys: %w", err)
	}
	type row struct{ id, ciphertext string }
	var values []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.ciphertext); err != nil {
			rows.Close()
			return fmt.Errorf("scan api key: %w", err)
		}
		values = append(values, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate api keys: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range values {
		value := strings.TrimSpace(r.ciphertext)
		if value == "" {
			continue
		}
		if secrets.IsSealed([]byte(value)) {
			// Validate and, when the envelope references an old rotation key,
			// re-encrypt it with the active key so rotation keys can be retired.
			encrypted, err := sealIfNeeded(keyring, secretPurposeAPIKey, []byte(value))
			if err != nil {
				return fmt.Errorf("existing api key %q is not decryptable: %w", r.id, err)
			}
			if encrypted == value {
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE api_keys SET secret_ciphertext = ?, updated_at = ? WHERE id = ?`, encrypted, formatTime(time.Now().UTC()), r.id); err != nil {
				return fmt.Errorf("update api key %q: %w", r.id, err)
			}
			continue
		}
		if !secrets.IsLegacyV1([]byte(value)) {
			return fmt.Errorf("api key %q has unrecognized ciphertext format", r.id)
		}
		if legacyMaster == "" {
			return fmt.Errorf("api key %q uses v1 but api_key_encryption_key is missing", r.id)
		}
		plain, err := secrets.DecryptLegacyAPIKeySecret(value, legacyMaster)
		if err != nil {
			return fmt.Errorf("decrypt legacy api key %q: %w", r.id, err)
		}
		encrypted, err := keyring.Seal(secretPurposeAPIKey, []byte(plain))
		if err != nil {
			return fmt.Errorf("re-encrypt api key %q: %w", r.id, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE api_keys SET secret_ciphertext = ?, updated_at = ? WHERE id = ?`, encrypted, formatTime(time.Now().UTC()), r.id); err != nil {
			return fmt.Errorf("update api key %q: %w", r.id, err)
		}
	}
	return nil
}

func rewrapAppSecrets(ctx context.Context, tx *sql.Tx, keyring *secrets.Keyring) error {
	rows, err := tx.QueryContext(ctx, `SELECT name, value FROM app_secrets ORDER BY name`)
	if err != nil {
		return fmt.Errorf("list app secrets: %w", err)
	}
	type row struct{ name, value string }
	var values []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.name, &r.value); err != nil {
			rows.Close()
			return fmt.Errorf("scan app secret: %w", err)
		}
		values = append(values, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate app secrets: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range values {
		if r.name == "api_key_encryption_key" {
			return fmt.Errorf("legacy api_key_encryption_key is still present")
		}
		rewrapped, err := rewrapString(keyring, appSecretPurpose(r.name), r.value)
		if err != nil {
			return fmt.Errorf("app secret %q: %w", r.name, err)
		}
		if rewrapped == strings.TrimSpace(r.value) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_secrets SET value = ?, updated_at = ? WHERE name = ?`, rewrapped, formatTime(time.Now().UTC()), r.name); err != nil {
			return fmt.Errorf("update app secret %q: %w", r.name, err)
		}
	}
	return nil
}

func rewrapAccountCredentials(ctx context.Context, tx *sql.Tx, keyring *secrets.Keyring) error {
	rows, err := tx.QueryContext(ctx, `SELECT account_id, user_blob FROM account_credentials`)
	if err != nil {
		return fmt.Errorf("list account credentials: %w", err)
	}
	type row struct {
		accountID string
		blob      []byte
	}
	var values []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.accountID, &r.blob); err != nil {
			rows.Close()
			return fmt.Errorf("scan account credential: %w", err)
		}
		values = append(values, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate account credentials: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range values {
		rewrapped, err := rewrapBytes(keyring, accountCredentialPurpose(r.accountID), r.blob)
		if err != nil {
			return fmt.Errorf("account credential %q: %w", r.accountID, err)
		}
		if string(rewrapped) == strings.TrimSpace(string(r.blob)) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE account_credentials SET user_blob = ?, updated_at = ? WHERE account_id = ?`, rewrapped, formatTime(time.Now().UTC()), r.accountID); err != nil {
			return fmt.Errorf("update credential for %q: %w", r.accountID, err)
		}
	}
	return nil
}

func rewrapCredentialPayloads(ctx context.Context, tx *sql.Tx, keyring *secrets.Keyring) error {
	rows, err := tx.QueryContext(ctx, `SELECT account_id, format, payload FROM account_credential_payloads`)
	if err != nil {
		return fmt.Errorf("list credential payloads: %w", err)
	}
	type row struct {
		accountID string
		format    string
		payload   []byte
	}
	var values []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.accountID, &r.format, &r.payload); err != nil {
			rows.Close()
			return fmt.Errorf("scan credential payload: %w", err)
		}
		values = append(values, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate credential payloads: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range values {
		purpose := credentialPayloadPurpose(r.accountID, r.format)
		rewrapped, err := rewrapBytes(keyring, purpose, r.payload)
		if err != nil {
			return fmt.Errorf("credential payload %q: %w", r.accountID, err)
		}
		if string(rewrapped) == strings.TrimSpace(string(r.payload)) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE account_credential_payloads SET payload = ?, updated_at = ? WHERE account_id = ? AND format = ?`,
			rewrapped, formatTime(time.Now().UTC()), r.accountID, r.format); err != nil {
			return fmt.Errorf("update credential payload for %q: %w", r.accountID, err)
		}
	}
	return nil
}

func rewrapAPIKeyCiphertexts(ctx context.Context, tx *sql.Tx, keyring *secrets.Keyring) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, secret_ciphertext FROM api_keys`)
	if err != nil {
		return fmt.Errorf("list api keys: %w", err)
	}
	type row struct{ id, ciphertext string }
	var values []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.ciphertext); err != nil {
			rows.Close()
			return fmt.Errorf("scan api key: %w", err)
		}
		values = append(values, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate api keys: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range values {
		value := strings.TrimSpace(r.ciphertext)
		if value == "" {
			continue
		}
		rewrapped, err := rewrapString(keyring, secretPurposeAPIKey, value)
		if err != nil {
			return fmt.Errorf("api key %q: %w", r.id, err)
		}
		if rewrapped == value {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE api_keys SET secret_ciphertext = ?, updated_at = ? WHERE id = ?`, rewrapped, formatTime(time.Now().UTC()), r.id); err != nil {
			return fmt.Errorf("update api key %q: %w", r.id, err)
		}
	}
	return nil
}

// rewrapString validates a v2 envelope and returns it unchanged when it already
// uses the active key; otherwise it decrypts with the matching rotation key and
// seals the plaintext with the active key.
func rewrapString(keyring *secrets.Keyring, purpose, value string) (string, error) {
	if keyring == nil {
		return "", fmt.Errorf("secret keyring required")
	}
	trimmed := strings.TrimSpace(value)
	if !secrets.IsSealed([]byte(trimmed)) {
		return "", fmt.Errorf("secret is not a v2 envelope")
	}
	if strings.HasPrefix(trimmed, secrets.VersionPrefix+keyring.ActiveKeyID()+".") {
		if _, err := keyring.Open(purpose, trimmed); err != nil {
			return "", err
		}
		return trimmed, nil
	}
	plain, err := keyring.Open(purpose, trimmed)
	if err != nil {
		return "", err
	}
	return keyring.Seal(purpose, plain)
}

func rewrapBytes(keyring *secrets.Keyring, purpose string, value []byte) ([]byte, error) {
	rewrapped, err := rewrapString(keyring, purpose, string(value))
	if err != nil {
		return nil, err
	}
	return []byte(rewrapped), nil
}

func sealIfNeeded(keyring *secrets.Keyring, purpose string, plaintext []byte) (string, error) {
	if secrets.IsSealed(plaintext) {
		return rewrapString(keyring, purpose, string(plaintext))
	}
	return keyring.Seal(purpose, plaintext)
}

func sealBytesIfNeeded(keyring *secrets.Keyring, purpose string, plaintext []byte) ([]byte, error) {
	if secrets.IsSealed(plaintext) {
		rewrapped, err := rewrapString(keyring, purpose, string(plaintext))
		if err != nil {
			return nil, err
		}
		return []byte(rewrapped), nil
	}
	sealed, err := keyring.Seal(purpose, plaintext)
	if err != nil {
		return nil, err
	}
	return []byte(sealed), nil
}

func (s *Store) verifyEncryptedSecrets(ctx context.Context) error {
	return s.verifySecrets(ctx, "")
}

func (s *Store) verifySecretsUseActiveKey(ctx context.Context, activeKeyID string) error {
	activeKeyID = strings.TrimSpace(activeKeyID)
	if activeKeyID == "" {
		return fmt.Errorf("active master key id unavailable")
	}
	return s.verifySecrets(ctx, activeKeyID)
}

type sqlQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Store) verifySecrets(ctx context.Context, activeKeyID string) error {
	if s == nil || s.db == nil || s.secrets == nil {
		return fmt.Errorf("secret keyring unavailable")
	}
	return verifySecretsWith(ctx, s.db, s.secrets, activeKeyID)
}

func verifySecretsWith(ctx context.Context, query sqlQueryer, keyring *secrets.Keyring, activeKeyID string) error {
	if query == nil || keyring == nil {
		return fmt.Errorf("secret keyring unavailable")
	}
	activePrefix := ""
	if activeKeyID != "" {
		activePrefix = secrets.VersionPrefix + activeKeyID + "."
	}
	check := func(kind, label, purpose, value string) error {
		if _, err := keyring.Open(purpose, value); err != nil {
			return fmt.Errorf("%s %q: %w", kind, label, err)
		}
		if activePrefix != "" && !strings.HasPrefix(strings.TrimSpace(value), activePrefix) {
			return fmt.Errorf("%s %q is not encrypted with active key %q", kind, label, activeKeyID)
		}
		return nil
	}
	rows, err := query.QueryContext(ctx, `SELECT name, value FROM app_secrets`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			rows.Close()
			return err
		}
		if name == "api_key_encryption_key" {
			rows.Close()
			return fmt.Errorf("legacy api_key_encryption_key is still present")
		}
		if err := check("app secret", name, appSecretPurpose(name), value); err != nil {
			rows.Close()
			return err
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	credentialRows, err := query.QueryContext(ctx, `SELECT account_id, user_blob FROM account_credentials`)
	if err != nil {
		return err
	}
	for credentialRows.Next() {
		var accountID string
		var blob []byte
		if err := credentialRows.Scan(&accountID, &blob); err != nil {
			credentialRows.Close()
			return err
		}
		if err := check("account credential", accountID, accountCredentialPurpose(accountID), string(blob)); err != nil {
			credentialRows.Close()
			return err
		}
	}
	if err := credentialRows.Err(); err != nil {
		credentialRows.Close()
		return err
	}
	if err := credentialRows.Close(); err != nil {
		return err
	}
	payloadRows, err := query.QueryContext(ctx, `SELECT account_id, format, payload FROM account_credential_payloads`)
	if err != nil {
		return err
	}
	for payloadRows.Next() {
		var accountID, format string
		var payload []byte
		if err := payloadRows.Scan(&accountID, &format, &payload); err != nil {
			payloadRows.Close()
			return err
		}
		if err := check("credential payload", accountID+":"+format, credentialPayloadPurpose(accountID, format), string(payload)); err != nil {
			payloadRows.Close()
			return err
		}
	}
	if err := payloadRows.Err(); err != nil {
		payloadRows.Close()
		return err
	}
	if err := payloadRows.Close(); err != nil {
		return err
	}
	keyRows, err := query.QueryContext(ctx, `SELECT id, secret_ciphertext FROM api_keys`)
	if err != nil {
		return err
	}
	for keyRows.Next() {
		var id, ciphertext string
		if err := keyRows.Scan(&id, &ciphertext); err != nil {
			keyRows.Close()
			return err
		}
		if strings.TrimSpace(ciphertext) == "" {
			continue
		}
		if err := check("api key", id, secretPurposeAPIKey, ciphertext); err != nil {
			keyRows.Close()
			return err
		}
	}
	if err := keyRows.Err(); err != nil {
		keyRows.Close()
		return err
	}
	return keyRows.Close()
}

func (s *Store) sealSecretString(purpose, plaintext string) (string, error) {
	if s == nil || s.secrets == nil {
		return plaintext, nil
	}
	return s.secrets.Seal(purpose, []byte(plaintext))
}

func (s *Store) openSecretString(purpose, value string) (string, error) {
	if s == nil || s.secrets == nil {
		return value, nil
	}
	if secrets.IsSealed([]byte(value)) {
		plain, err := s.secrets.Open(purpose, value)
		if err != nil {
			return "", err
		}
		return string(plain), nil
	}
	if value == "" {
		return "", nil
	}
	return "", fmt.Errorf("plaintext secret encountered after secure store initialization")
}

func (s *Store) sealSecretBytes(purpose string, plaintext []byte) ([]byte, error) {
	if s == nil || s.secrets == nil {
		return plaintext, nil
	}
	return sealBytesIfNeeded(s.secrets, purpose, plaintext)
}

func (s *Store) openSecretBytes(purpose string, value []byte) ([]byte, error) {
	if s == nil || s.secrets == nil {
		return value, nil
	}
	if secrets.IsSealed(value) {
		return s.secrets.Open(purpose, string(value))
	}
	if len(value) == 0 {
		return []byte{}, nil
	}
	return nil, fmt.Errorf("plaintext secret encountered after secure store initialization")
}

// EncryptSecret seals a value with the store's keyring for the supplied
// purpose. It is used by control for API-key envelopes.
func (s *Store) EncryptSecret(purpose string, plaintext []byte) (string, error) {
	if s == nil || s.secrets == nil {
		return "", fmt.Errorf("secret keyring unavailable")
	}
	return s.secrets.Seal(purpose, plaintext)
}

// DecryptSecret opens a value with the store's keyring for the supplied
// purpose.
func (s *Store) DecryptSecret(purpose, ciphertext string) ([]byte, error) {
	if s == nil || s.secrets == nil {
		return nil, fmt.Errorf("secret keyring unavailable")
	}
	return s.secrets.Open(purpose, ciphertext)
}
