package update

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// CredentialMigrationState is the read-only migration evidence recorded by the
// store in secret_migration_state when plaintext/v1 credentials were sealed
// into v2 envelopes.
type CredentialMigrationState struct {
	Completed            bool
	MasterKeyID          string
	CompletedAt          string
	BackupSHA256         string
	BackupQuickCheck     string
	BackupVerifiedAt     string
	MinCompatibleVersion string
}

// ValidateCredentialMigrationState rejects missing or inconsistent migration
// evidence instead of assuming a rollback target can read the credential data.
func ValidateCredentialMigrationState(state CredentialMigrationState) error {
	if !state.Completed || strings.TrimSpace(state.MasterKeyID) == "" {
		return fmt.Errorf("completed credential migration marker or master key id missing")
	}
	if len(state.BackupSHA256) != 64 {
		return fmt.Errorf("credential migration backup sha256 missing or malformed")
	}
	if _, err := hex.DecodeString(state.BackupSHA256); err != nil {
		return fmt.Errorf("credential migration backup sha256 malformed: %w", err)
	}
	if strings.TrimSpace(state.BackupQuickCheck) != "ok" {
		return fmt.Errorf("credential migration backup quick_check missing or failed")
	}
	if _, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(state.BackupVerifiedAt)); err != nil {
		return fmt.Errorf("credential migration backup verified_at missing or malformed")
	}
	if state.MinCompatibleVersion != CredentialEnvelopeV2 {
		return fmt.Errorf("unsupported credential envelope minimum compatible version %q", state.MinCompatibleVersion)
	}
	return nil
}

// ReadCredentialMigrationState reads the store's migration completion metadata
// from a SQLite database file without decrypting secrets or mutating the file.
func ReadCredentialMigrationState(ctx context.Context, path string) (CredentialMigrationState, error) {
	if strings.TrimSpace(path) == "" {
		return CredentialMigrationState{}, fmt.Errorf("sqlite database path required")
	}
	db, err := sql.Open("sqlite", sqliteReadOnlyDSN(path))
	if err != nil {
		return CredentialMigrationState{}, fmt.Errorf("open sqlite database for credential migration state: %w", err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	var state CredentialMigrationState
	err = db.QueryRowContext(ctx, `
SELECT master_key_id, completed_at, backup_sha256, backup_quick_check, backup_verified_at, min_compatible_version
FROM secret_migration_state WHERE id = 1`).Scan(
		&state.MasterKeyID, &state.CompletedAt, &state.BackupSHA256,
		&state.BackupQuickCheck, &state.BackupVerifiedAt, &state.MinCompatibleVersion,
	)
	if err != nil && err != sql.ErrNoRows {
		return CredentialMigrationState{}, fmt.Errorf("read credential migration state: %w", err)
	}
	state.Completed = strings.TrimSpace(state.CompletedAt) != ""
	return state, nil
}

// ValidateRollbackTargetVersion checks a target version against the persisted
// compatibility floor. The store's credential-envelope migration evidence is
// checked separately against the verified SQLite backup before execution.
func ValidateRollbackTargetVersion(target, floorVersion string) error {
	targetVersion, err := ParseVersion(target)
	if err != nil {
		return fmt.Errorf("invalid rollback target version")
	}
	if floor := strings.TrimSpace(floorVersion); floor != "" {
		minimum, err := ParseVersion(floor)
		if err != nil {
			return fmt.Errorf("updater minimum compatible version is invalid: %q", floor)
		}
		if targetVersion.Compare(minimum) < 0 {
			return fmt.Errorf("rollback target %s is incompatible with the migrated credential floor %s", target, minimum.String())
		}
	}
	return nil
}

// ValidateCredentialEnvelopeCompatibility binds a rollback target to the
// persisted compatibility floor and checks the credential-envelope migration
// evidence in a verified SQLite backup when one is supplied.
//
// A legacy deployment with no envelope migration needs no backup evidence: a
// missing floor/backup pair is allowed only as that explicit legacy case. Once
// a floor is declared, rollback targets below it are rejected; if a backup is
// supplied, its secret_migration_state is authoritative. Any credential
// envelope migration indicated by that state must carry complete v2 evidence
// and a compatibility floor; missing or malformed evidence fails closed.
func ValidateCredentialEnvelopeCompatibility(ctx context.Context, target, floorVersion, backupPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	targetVersion, err := ParseVersion(target)
	if err != nil {
		return fmt.Errorf("invalid rollback target version")
	}
	floor := strings.TrimSpace(floorVersion)
	if floor != "" {
		minimum, err := ParseVersion(floor)
		if err != nil {
			return fmt.Errorf("updater minimum compatible version is invalid: %q", floor)
		}
		if targetVersion.Compare(minimum) < 0 {
			return fmt.Errorf("rollback target %s is incompatible with the migrated credential floor %s", target, minimum.String())
		}
	}
	path := strings.TrimSpace(backupPath)
	if path == "" {
		// No backup evidence exists for this deployment; compatibility is
		// governed solely by any declared version floor above.
		return nil
	}
	state, err := ReadCredentialMigrationState(ctx, path)
	if err != nil {
		return err
	}
	if !state.Completed && strings.TrimSpace(state.MinCompatibleVersion) == "" {
		// Explicit legacy backup: no credential-envelope migration ran.
		return nil
	}
	if err := ValidateCredentialMigrationState(state); err != nil {
		return err
	}
	if floor == "" {
		return fmt.Errorf("rollback target %s is incompatible with migrated credential envelope %s: updater compatibility floor is missing", target, state.MinCompatibleVersion)
	}
	return nil
}

// validateRollbackEvidence is the coordinator-facing wrapper over the shared
// credential-envelope compatibility contract. A declared compatibility floor
// requires a verified backup path; a legacy deployment with neither floor nor
// migration evidence remains allowed.
func validateRollbackEvidence(target, floorVersion, backupPath string) error {
	if strings.TrimSpace(floorVersion) != "" && strings.TrimSpace(backupPath) == "" {
		return fmt.Errorf("rollback target %s is incompatible with credential envelope: verified backup path is missing", target)
	}
	return ValidateCredentialEnvelopeCompatibility(context.Background(), target, floorVersion, backupPath)
}
