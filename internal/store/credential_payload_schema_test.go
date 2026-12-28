package store

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestMigration047PreservesPayloadsAndCreatesCompositePrimaryKey(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	legacy, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	account, err := legacy.Create(ctx, accounts.CreateAccount{Name: "legacy-account", Provider: "qoder", Region: "global"})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}

	// Recreate the pre-047 table shape and remove the 047 bookkeeping row so
	// reopening exercises the real migration path rather than a fresh schema.
	if _, err := legacy.DB().ExecContext(ctx, `DROP TABLE account_credential_payloads`); err != nil {
		t.Fatalf("drop composite payload table: %v", err)
	}
	if _, err := legacy.DB().ExecContext(ctx, `
CREATE TABLE account_credential_payloads (
  account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
  format TEXT NOT NULL,
  payload BLOB NOT NULL,
  updated_at TEXT NOT NULL
)`); err != nil {
		t.Fatalf("recreate legacy payload table: %v", err)
	}
	const legacyFormat = "qoder-native-v1"
	legacyPayload := []byte(`{"legacy":"payload"}`)
	const legacyUpdatedAt = "2025-01-02T03:04:05Z"
	if _, err := legacy.DB().ExecContext(ctx, `
INSERT INTO account_credential_payloads (account_id, format, payload, updated_at) VALUES (?, ?, ?, ?)`,
		account.ID, legacyFormat, legacyPayload, legacyUpdatedAt); err != nil {
		t.Fatalf("seed legacy payload: %v", err)
	}
	if _, err := legacy.DB().ExecContext(ctx, `DELETE FROM schema_migrations WHERE filename = ?`, "047_credential_payload_composite_key.sql"); err != nil {
		t.Fatalf("remove 047 migration record: %v", err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("close legacy store: %v", err)
	}

	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("reopen and migrate: %v", err)
	}
	defer store.Close()

	assertCredentialPayloadPrimaryKey(t, store, "account_id", "format")

	var format string
	var payload []byte
	var updatedAt string
	if err := store.DB().QueryRowContext(ctx, `
SELECT format, payload, updated_at FROM account_credential_payloads WHERE account_id = ?`, account.ID).
		Scan(&format, &payload, &updatedAt); err != nil {
		t.Fatalf("read migrated payload: %v", err)
	}
	if format != legacyFormat || !bytes.Equal(payload, legacyPayload) || updatedAt != legacyUpdatedAt {
		t.Fatalf("migrated payload = (%q, %q, %q), want (%q, %q, %q)",
			format, payload, updatedAt, legacyFormat, legacyPayload, legacyUpdatedAt)
	}

	const patFormat = "qoder-pat-v1"
	patPayload := []byte("new-pat-payload")
	updatedLegacyPayload := []byte("updated-native-payload")
	if err := store.SaveCredentialPayload(ctx, account.ID, patFormat, patPayload); err != nil {
		t.Fatalf("save pat payload: %v", err)
	}
	if err := store.SaveCredentialPayload(ctx, account.ID, legacyFormat, updatedLegacyPayload); err != nil {
		t.Fatalf("update native payload: %v", err)
	}

	var count int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM account_credential_payloads WHERE account_id = ?`, account.ID).Scan(&count); err != nil {
		t.Fatalf("count payloads: %v", err)
	}
	if count != 2 {
		t.Fatalf("payload count = %d, want 2 (one per format)", count)
	}
	for format, want := range map[string][]byte{legacyFormat: updatedLegacyPayload, patFormat: patPayload} {
		var got []byte
		if err := store.DB().QueryRowContext(ctx, `
SELECT payload FROM account_credential_payloads WHERE account_id = ? AND format = ?`, account.ID, format).Scan(&got); err != nil {
			t.Fatalf("read payload %q: %v", format, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("payload %q = %q, want %q", format, got, want)
		}
	}

	// The compatibility loader has no format argument: the newest row wins,
	// and format ASC is the deterministic tie-breaker.
	if _, err := store.DB().ExecContext(ctx, `
UPDATE account_credential_payloads SET updated_at = ? WHERE account_id = ? AND format = ?`,
		"2026-02-01T00:00:00Z", account.ID, legacyFormat); err != nil {
		t.Fatalf("set native timestamp: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
UPDATE account_credential_payloads SET updated_at = ? WHERE account_id = ? AND format = ?`,
		"2026-03-01T00:00:00Z", account.ID, patFormat); err != nil {
		t.Fatalf("set pat timestamp: %v", err)
	}
	gotFormat, gotPayload, err := store.LoadCredentialPayload(ctx, account.ID)
	if err != nil {
		t.Fatalf("load newest payload: %v", err)
	}
	if gotFormat != patFormat || !bytes.Equal(gotPayload, patPayload) {
		t.Fatalf("LoadCredentialPayload = (%q, %q), want (%q, %q)", gotFormat, gotPayload, patFormat, patPayload)
	}

	const tiedUpdatedAt = "2026-04-01T00:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
UPDATE account_credential_payloads SET updated_at = ? WHERE account_id = ?`, tiedUpdatedAt, account.ID); err != nil {
		t.Fatalf("tie payload timestamps: %v", err)
	}
	gotFormat, gotPayload, err = store.LoadCredentialPayload(ctx, account.ID)
	if err != nil {
		t.Fatalf("load tied payload: %v", err)
	}
	if gotFormat != legacyFormat || !bytes.Equal(gotPayload, updatedLegacyPayload) {
		t.Fatalf("tied LoadCredentialPayload = (%q, %q), want (%q, %q)", gotFormat, gotPayload, legacyFormat, updatedLegacyPayload)
	}

	if err := store.Delete(ctx, account.ID); err != nil {
		t.Fatalf("delete account: %v", err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM account_credential_payloads WHERE account_id = ?`, account.ID).Scan(&count); err != nil {
		t.Fatalf("count payloads after cascade: %v", err)
	}
	if count != 0 {
		t.Fatalf("payloads after account delete = %d, want 0 (foreign key cascade preserved)", count)
	}
}

func assertCredentialPayloadPrimaryKey(t *testing.T, store *Store, want ...string) {
	t.Helper()
	rows, err := store.DB().QueryContext(context.Background(), `PRAGMA table_info(account_credential_payloads)`)
	if err != nil {
		t.Fatalf("pragma table_info: %v", err)
	}
	defer rows.Close()

	type column struct {
		name string
		pk   int
	}
	var columns []column
	for rows.Next() {
		var (
			cid        int
			name       string
			columnType string
			notNull    int
			defaultVal sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultVal, &pk); err != nil {
			t.Fatalf("scan table_info: %v", err)
		}
		columns = append(columns, column{name: name, pk: pk})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate table_info: %v", err)
	}

	primary := make([]string, len(want))
	for _, col := range columns {
		if col.pk > 0 {
			if col.pk > len(primary) {
				t.Fatalf("primary key position %d out of range for %q", col.pk, col.name)
			}
			primary[col.pk-1] = col.name
		}
	}
	if strings.Join(primary, ",") != strings.Join(want, ",") {
		t.Fatalf("primary key columns = %v, want %v", primary, want)
	}
}

func TestStoreAPIKeySecretSealsOpensAndFailsClosed(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "secure.db")
	ring := testKeyring(t, "master-1", testMasterKey(1), nil)
	store, err := OpenStoreWithSecrets(ctx, dbPath, ring, filepath.Join(root, "backups"))
	if err != nil {
		t.Fatalf("OpenStoreWithSecrets: %v", err)
	}
	defer store.Close()

	const secret = "sk_secure_api_key_value"
	sealed, err := store.SealAPIKeySecret(secret)
	if err != nil {
		t.Fatalf("SealAPIKeySecret: %v", err)
	}
	if !strings.HasPrefix(sealed, "v2.master-1.") || strings.Contains(sealed, secret) {
		t.Fatalf("sealed secret = %q, want encrypted v2 envelope", sealed)
	}
	opened, err := store.OpenAPIKeySecret(sealed)
	if err != nil {
		t.Fatalf("OpenAPIKeySecret: %v", err)
	}
	if opened != secret {
		t.Fatalf("opened secret = %q, want %q", opened, secret)
	}

	stored, err := store.InsertAPIKey(ctx, accounts.StoredAPIKey{
		Name:             "secure",
		Prefix:           accounts.APIKeyPrefix(secret),
		KeyHash:          accounts.HashAPIKey(secret),
		SecretCiphertext: sealed,
		Enabled:          true,
	})
	if err != nil {
		t.Fatalf("InsertAPIKey: %v", err)
	}
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	var storedCiphertext string
	if err := raw.QueryRowContext(ctx, `SELECT secret_ciphertext FROM api_keys WHERE id = ?`, stored.ID).Scan(&storedCiphertext); err != nil {
		raw.Close()
		t.Fatalf("read raw api key secret: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw sqlite: %v", err)
	}
	if storedCiphertext != sealed || strings.Contains(storedCiphertext, secret) {
		t.Fatalf("raw api key ciphertext = %q, want %q without plaintext", storedCiphertext, sealed)
	}
	for _, filePath := range []string{dbPath, dbPath + "-wal"} {
		data, err := os.ReadFile(filePath)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatalf("read %s: %v", filePath, err)
		}
		if bytes.Contains(data, []byte(secret)) {
			t.Fatalf("sqlite file %s contains plaintext api key", filePath)
		}
	}

	wrongKeyStore := &Store{secrets: testKeyring(t, "master-2", testMasterKey(2), nil)}
	if _, err := wrongKeyStore.OpenAPIKeySecret(sealed); err == nil {
		t.Fatal("OpenAPIKeySecret succeeded with the wrong master key")
	}
	if _, err := store.OpenAPIKeySecret(secret); err == nil {
		t.Fatal("OpenAPIKeySecret accepted unsealed plaintext with a keyring configured")
	}
}

func TestStoreAPIKeySecretWithoutKeyringKeepsLegacySemantics(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	const secret = "sk_legacy_compat_value"
	sealed, err := store.SealAPIKeySecret(secret)
	if err != nil {
		t.Fatalf("SealAPIKeySecret: %v", err)
	}
	if sealed != secret {
		t.Fatalf("sealed without keyring = %q, want plaintext compatibility value", sealed)
	}
	opened, err := store.OpenAPIKeySecret(sealed)
	if err != nil {
		t.Fatalf("OpenAPIKeySecret: %v", err)
	}
	if opened != secret {
		t.Fatalf("opened without keyring = %q, want %q", opened, secret)
	}
}
