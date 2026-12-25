package update

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func createBackupFixture(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE sample (id INTEGER PRIMARY KEY, value TEXT NOT NULL); INSERT INTO sample(value) VALUES ('ok')`); err != nil {
		t.Fatal(err)
	}
}

func TestVerifySQLiteBackupQuickCheckHashAndReadability(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backup.db")
	createBackupFixture(t, path)
	verification, err := VerifySQLiteBackup(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(verification.SHA256) != 64 || verification.Size == 0 || verification.QuickCheck != "ok" {
		t.Fatalf("verification = %+v", verification)
	}
	if _, err := VerifySQLiteBackup(context.Background(), path); err != nil {
		t.Fatalf("second verification failed: %v", err)
	}
	corrupt := filepath.Join(t.TempDir(), "corrupt.db")
	if err := os.WriteFile(corrupt, []byte("not a sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifySQLiteBackup(context.Background(), corrupt); err == nil {
		t.Fatal("corrupt sqlite backup accepted")
	}
}

func TestParseBackupRetentionBounds(t *testing.T) {
	for _, input := range []string{"", "1", "3", "20"} {
		if _, err := ParseBackupRetention(input); err != nil {
			t.Fatalf("ParseBackupRetention(%q) = %v", input, err)
		}
	}
	for _, input := range []string{"0", "-1", "21", "abc"} {
		if _, err := ParseBackupRetention(input); err == nil {
			t.Fatalf("ParseBackupRetention(%q) unexpectedly succeeded", input)
		}
	}
}

func TestHostTransitionTableRejectsIllegalTransitions(t *testing.T) {
	if !CanHostTransition(HostStateQueued, HostStateRecreating) {
		t.Fatal("queued -> recreating must be allowed")
	}
	if CanHostTransition(HostStateIdle, HostStateSucceeded) {
		t.Fatal("idle -> succeeded must be rejected")
	}
	if CanHostTransition(HostStateSucceeded, HostStateChecking) {
		t.Fatal("terminal -> checking must be rejected")
	}
	if CanHostTransition(HostStateInterrupted, HostStateQueued) {
		t.Fatal("interrupted must require recovery before a new job")
	}
	if !IsHostRecoverableState(HostStateUnknown) || !IsHostRecoverableState(HostStateInterrupted) {
		t.Fatal("recoverable states not recognized")
	}
}

func TestCoordinatorTransitionTableRejectsIllegalTransitions(t *testing.T) {
	if !CanCoordinatorTransition(CoordinatorStateRunning, CoordinatorStateSucceeded) {
		t.Fatal("running -> succeeded must be allowed")
	}
	if CanCoordinatorTransition(CoordinatorStateSucceeded, CoordinatorStateChecking) {
		t.Fatal("terminal -> checking must be rejected")
	}
	if !IsCoordinatorTerminalState(CoordinatorStateRolledBack) {
		t.Fatal("rolled_back must be terminal")
	}
}

func TestCheckerReadsMinimumCompatibleVersionMarker(t *testing.T) {
	source := &releaseSourceStub{releases: []Release{{
		TagName: "v0.9.0",
		Body:    "notes\n<!-- cli2api-min-compatible-version: v0.8.19 -->\n",
	}}}
	info, err := NewChecker("v0.8.19", source).Check(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if info.MinCompatibleVersion != "v0.8.19" {
		t.Fatalf("minimum compatible version = %q", info.MinCompatibleVersion)
	}
	source.releases[0].Body = "notes\n<!-- cli2api-min-compatible-version: not-a-version -->\n"
	if _, err := NewChecker("v0.8.19", source).Check(context.Background(), true); err == nil {
		t.Fatal("invalid compatibility marker was accepted")
	}
}
