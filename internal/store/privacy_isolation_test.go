package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func openPrivacyStore(t *testing.T, root string) *Store {
	t.Helper()
	ring := testKeyring(t, "privacy-test-key", testMasterKey(0xab), nil)
	s, err := OpenStoreWithSecrets(context.Background(), filepath.Join(root, "qoder.db"), ring, filepath.Join(root, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func privacySnapshot(t *testing.T, s *Store) []byte {
	t.Helper()
	backup, err := s.Backup(context.Background(), s.schemaBackupDir, 3)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(backup.Path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A snapshot that lost the credential rows would also pass a plaintext scan.
// Check that both credential representations can be decrypted after restore.
func TestBackupRestoreRoundTripPreservesAllData(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s := openPrivacyStore(t, root)
	primary, err := s.Create(ctx, accounts.CreateAccount{Name: "primary", Provider: "qoder", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	secondary, err := s.Create(ctx, accounts.CreateAccount{Name: "secondary", Provider: "workbuddy", Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	const secret = "PLAINTEXT_SECRET_MUST_NOT_APPEAR_IN_BACKUP"
	if err := s.SetSecret(ctx, "proxy_api_key", secret); err != nil {
		t.Fatal(err)
	}
	cred := accounts.NativeCredential{UserBlob: []byte("NATIVE_BLOB_SENTINEL_CI_TEST"), MachineID: "machine-ci"}
	if err := s.SaveCredential(ctx, primary.ID, "native", cred); err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"token":"PAYLOAD_SENTINEL_CI_TEST"}`)
	if err := s.SaveCredentialPayload(ctx, primary.ID, "qoder-pat-v1", payload); err != nil {
		t.Fatal(err)
	}

	raw := privacySnapshot(t, s)
	for _, marker := range [][]byte{[]byte(secret), cred.UserBlob, []byte("PAYLOAD_SENTINEL_CI_TEST")} {
		if bytes.Contains(raw, marker) {
			t.Fatal("backup contains plaintext secret or credential material")
		}
	}
	// Migration evidence is bound to the database path. Replace the closed
	// database in place, as the host updater does on rollback.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(s.path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(s.path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	restored := openPrivacyStore(t, root)
	for _, want := range []accounts.Account{primary, secondary} {
		got, err := restored.Get(ctx, want.ID)
		if err != nil || got.Name != want.Name || got.Provider != want.Provider || got.Enabled != want.Enabled {
			t.Fatalf("restored account %s does not match: %v", want.ID, err)
		}
	}
	if got, ok, err := restored.GetSecret(ctx, "proxy_api_key"); err != nil || !ok || got != secret {
		t.Fatalf("restored secret does not match: %v", err)
	}
	if got, err := restored.LoadCredential(ctx, primary.ID); err != nil || !bytes.Equal(got.UserBlob, cred.UserBlob) || got.MachineID != cred.MachineID {
		t.Fatalf("restored native credential does not match: %v", err)
	}
	if format, got, err := restored.LoadCredentialPayload(ctx, primary.ID); err != nil || format != "qoder-pat-v1" || !bytes.Equal(got, payload) {
		t.Fatalf("restored credential payload does not match: %v", err)
	}
}

func TestTwoStoresDoNotShareAccountData(t *testing.T) {
	ctx := context.Background()
	a := openPrivacyStore(t, t.TempDir())
	b := openPrivacyStore(t, t.TempDir())
	account, err := a.Create(ctx, accounts.CreateAccount{Name: "only-in-A", Provider: "workbuddy"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Get(ctx, account.ID); !errors.Is(err, accounts.ErrAccountNotFound) {
		t.Fatalf("lookup in other store: got %v, want account not found", err)
	}
}

func TestTwoStoresDoNotShareSecrets(t *testing.T) {
	ctx := context.Background()
	a := openPrivacyStore(t, t.TempDir())
	b := openPrivacyStore(t, t.TempDir())
	const name = "proxy_api_key"
	if err := a.SetSecret(ctx, name, "SECRET_FOR_A"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := b.GetSecret(ctx, name); err != nil || ok {
		t.Fatalf("secret unexpectedly present or lookup failed in B: %v", err)
	}
	if err := b.SetSecret(ctx, name, "SECRET_FOR_B"); err != nil {
		t.Fatal(err)
	}
	for s, want := range map[*Store]string{a: "SECRET_FOR_A", b: "SECRET_FOR_B"} {
		if got, ok, err := s.GetSecret(ctx, name); err != nil || !ok || got != want {
			t.Fatalf("store did not retain its own secret: %v", err)
		}
	}
}

func TestBackupSHA256MatchesActualFileContent(t *testing.T) {
	s := openPrivacyStore(t, t.TempDir())
	backup, verification, err := s.createVerifiedBackup(context.Background(), s.schemaBackupDir, 3)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(backup.Path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if verification.SHA256 != hex.EncodeToString(sum[:]) || verification.Size != int64(len(raw)) || verification.QuickCheck != "ok" {
		t.Fatalf("recorded verification does not match published snapshot: %+v", verification)
	}
}

func TestBackupPruningAllowsSecureRestart(t *testing.T) {
	for _, kind := range []string{"update", "schema"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			s := openPrivacyStore(t, root)
			dir := s.schemaBackupDir
			unrelated := filepath.Join(dir, "qoder-operator.db")
			if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			var latest string
			for i := 0; i < 3; i++ {
				if kind == "update" {
					backup, err := s.Backup(ctx, dir, 1)
					if err != nil {
						t.Fatal(err)
					}
					latest = backup.Path
				} else {
					backup, err := s.createSchemaMigrationBackup(ctx, dir, 1)
					if err != nil {
						t.Fatal(err)
					}
					latest = backup.Path
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			openPrivacyStore(t, root)
			if data, err := os.ReadFile(unrelated); err != nil || string(data) != "keep" {
				t.Fatalf("pruning changed an unrelated file: %v", err)
			}
			if _, err := os.Stat(latest); err != nil {
				t.Fatalf("latest snapshot missing: %v", err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 3 {
				t.Fatalf("expected latest snapshot, active evidence and unrelated file, got %d entries: %v", len(entries), err)
			}
		})
	}
}

func TestBackupCapturesRequestLogs(t *testing.T) {
	ctx := context.Background()
	s := openPrivacyStore(t, t.TempDir())
	const id = "privacy-log-fixture"
	if err := s.InsertRequestLog(ctx, accounts.RequestLog{ID: id, RequestedModel: "model-ci"}); err != nil {
		t.Fatal(err)
	}
	// Verify that a snapshot captures a change to an existing log field, not
	// merely that an empty database lacks the synthetic marker.
	const marker = "SYNTHETIC_PROMPT_CONTENT_7f3a9b2c"
	before := privacySnapshot(t, s)
	if !bytes.Contains(before, []byte(id)) || bytes.Contains(before, []byte(marker)) {
		t.Fatal("expected request metadata without the synthetic content")
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE request_logs SET error_message = ? WHERE id = ?`, marker, id); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(privacySnapshot(t, s), []byte(marker)) {
		t.Fatal("backup failed to capture the injected request-log content")
	}
}
