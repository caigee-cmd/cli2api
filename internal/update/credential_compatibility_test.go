package update

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func createMigrationFixture(t *testing.T, path string, state CredentialMigrationState) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	createBackupFixture(t, path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE secret_migration_state (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		master_key_id TEXT NOT NULL,
		completed_at TEXT NOT NULL,
		backup_path TEXT NOT NULL,
		backup_sha256 TEXT NOT NULL,
		backup_quick_check TEXT NOT NULL,
		backup_verified_at TEXT NOT NULL,
		min_compatible_version TEXT NOT NULL
	)`); err != nil {
		t.Fatal(err)
	}
	if state.MasterKeyID == "" {
		return
	}
	if _, err := db.Exec(`INSERT INTO secret_migration_state
		(id, master_key_id, completed_at, backup_path, backup_sha256, backup_quick_check, backup_verified_at, min_compatible_version)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?)`,
		state.MasterKeyID, state.CompletedAt, "/data/backups/pre-migration.db",
		state.BackupSHA256, state.BackupQuickCheck, state.BackupVerifiedAt, state.MinCompatibleVersion,
	); err != nil {
		t.Fatal(err)
	}
}

func validMigrationState() CredentialMigrationState {
	return CredentialMigrationState{
		MasterKeyID:          "active-1",
		CompletedAt:          "2026-12-24T00:00:00Z",
		BackupSHA256:         strings.Repeat("a", 64),
		BackupQuickCheck:     "ok",
		BackupVerifiedAt:     "2026-12-24T00:00:00Z",
		MinCompatibleVersion: CredentialEnvelopeV2,
	}
}

func TestValidateCredentialEnvelopeCompatibilityFailsClosedOnMissingEnvelopeEvidence(t *testing.T) {
	migrated := filepath.Join(t.TempDir(), "migrated.db")
	createMigrationFixture(t, migrated, validMigrationState())

	cases := []struct {
		name       string
		target     string
		floor      string
		backupPath string
	}{
		{name: "migrated backup with missing floor", target: "v0.8.19", backupPath: migrated},
		{name: "target below floor", target: "v0.8.18", floor: "v0.8.19", backupPath: migrated},
		{name: "invalid floor", target: "v0.8.19", floor: "not-a-version", backupPath: migrated},
		{name: "corrupt backup", target: "v0.8.19", floor: "v0.8.19", backupPath: filepath.Join(t.TempDir(), "missing.db")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateCredentialEnvelopeCompatibility(context.Background(), tc.target, tc.floor, tc.backupPath); err == nil {
				t.Fatal("missing envelope compatibility evidence was accepted")
			}
		})
	}
}

func TestValidateCredentialEnvelopeCompatibilityPreservesLegacyAndMigratedCases(t *testing.T) {
	// Explicit legacy case: no credential-envelope migration, no floor, no backup.
	if err := ValidateCredentialEnvelopeCompatibility(context.Background(), "v0.8.19", "", ""); err != nil {
		t.Fatalf("legacy no-envelope case rejected: %v", err)
	}
	legacy := filepath.Join(t.TempDir(), "legacy.db")
	createMigrationFixture(t, legacy, CredentialMigrationState{})
	if err := ValidateCredentialEnvelopeCompatibility(context.Background(), "v0.8.19", "v0.8.19", legacy); err != nil {
		t.Fatalf("legacy no-migration backup rejected: %v", err)
	}

	migrated := filepath.Join(t.TempDir(), "migrated.db")
	createMigrationFixture(t, migrated, validMigrationState())
	if err := ValidateCredentialEnvelopeCompatibility(context.Background(), "v0.8.19", "v0.8.19", migrated); err != nil {
		t.Fatalf("valid migrated case rejected: %v", err)
	}

	incomplete := validMigrationState()
	incomplete.BackupQuickCheck = ""
	incompletePath := filepath.Join(t.TempDir(), "incomplete.db")
	createMigrationFixture(t, incompletePath, incomplete)
	if err := ValidateCredentialEnvelopeCompatibility(context.Background(), "v0.8.19", "v0.8.19", incompletePath); err == nil {
		t.Fatal("incomplete migration evidence was accepted")
	}
}

func TestValidateRollbackCompatibilityReadsRealBackupFixture(t *testing.T) {
	// Legacy rollback target with no envelope floor or backup path.
	info := Info{RollbackVersions: []Release{{TagName: "v0.8.18"}, {TagName: "v0.8.19"}}}
	if err := validateRollbackCompatibility("v0.8.19", AgentStatus{}, info); err != nil {
		t.Fatalf("legacy rollback rejected: %v", err)
	}
	legacy := filepath.Join(t.TempDir(), "legacy.db")
	createMigrationFixture(t, legacy, CredentialMigrationState{})
	status := AgentStatus{MinimumCompatibleVersion: "v0.8.19", BackupPath: legacy}
	if err := validateRollbackCompatibility("v0.8.19", status, info); err != nil {
		t.Fatalf("compatible legacy rollback rejected: %v", err)
	}
	if err := validateRollbackCompatibility("v0.8.18", status, info); err == nil || !strings.Contains(err.Error(), "incompatible") {
		t.Fatalf("rollback below floor accepted: %v", err)
	}
	migrated := filepath.Join(t.TempDir(), "migrated.db")
	createMigrationFixture(t, migrated, validMigrationState())
	if err := validateRollbackCompatibility("v0.8.19", AgentStatus{MinimumCompatibleVersion: "v0.8.19", BackupPath: migrated}, info); err != nil {
		t.Fatalf("compatible migrated rollback rejected: %v", err)
	}
}

func TestValidateRollbackEvidenceFailsClosedWhenFloorAndBackupAreMissing(t *testing.T) {
	// A floor without a verified backup fails closed.
	if err := validateRollbackEvidence("v0.8.19", "v0.8.19", ""); err == nil || !strings.Contains(err.Error(), "incompatible") {
		t.Fatalf("floor without backup path error = %v", err)
	}
	if err := validateRollbackEvidence("v0.8.19", "v0.8.19", "/data/backups/qoder-backup.db"); err == nil {
		t.Fatal("missing backup file was accepted")
	}
	// A rollback below the declared floor fails closed.
	if err := validateRollbackEvidence("v0.8.18", "v0.8.19", ""); err == nil || !strings.Contains(err.Error(), "incompatible") {
		t.Fatalf("rollback below floor error = %v", err)
	}
}
