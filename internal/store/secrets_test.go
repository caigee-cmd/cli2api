package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/secrets"
)

func testMasterKey(fill byte) []byte {
	key := make([]byte, 32)
	for i := range key {
		key[i] = fill
	}
	return key
}

func testKeyring(t *testing.T, activeID string, active []byte, rotations map[string][]byte) *secrets.Keyring {
	t.Helper()
	ring, err := secrets.New(activeID, active, rotations)
	if err != nil {
		t.Fatalf("new keyring: %v", err)
	}
	return ring
}

func TestOpenStoreWithSecretsRestrictsExistingDataDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows ACLs do not use POSIX mode bits")
	}

	dataDir := filepath.Join(t.TempDir(), "shared-data")
	if err := os.Mkdir(dataDir, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dataDir, 0o770); err != nil {
		t.Fatal(err)
	}

	databasePath := filepath.Join(dataDir, "qoder.db")
	store, err := OpenStoreWithSecrets(context.Background(), databasePath, testKeyring(t, "active", testMasterKey(0x77), nil), filepath.Join(dataDir, "backups"))
	if err != nil {
		t.Fatalf("open secure store and enforce private permissions: %v", err)
	}
	defer store.Close()

	info, err := os.Stat(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Fatalf("data directory mode = %04o, want 0700", got)
	}

	info, err = os.Stat(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("database mode = %04o, want 0600", got)
	}
}

func TestSQLiteMemoryPathRequiresARealMemoryURI(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{path: ":memory:", want: true},
		{path: "file::memory:?cache=shared", want: true},
		{path: "file:shared?mode=memory&cache=shared", want: true},
		{path: "/data/database-mode=memory.sqlite", want: false},
		{path: "relative/mode=memory.db", want: false},
	}
	for _, tc := range cases {
		if got := sqliteMemoryPath(tc.path); got != tc.want {
			t.Errorf("sqliteMemoryPath(%q) = %t, want %t", tc.path, got, tc.want)
		}
	}
}

type legacySecretFixture struct {
	secretName    string
	secretValue   string
	accountID     string
	userBlob      []byte
	payloadFormat string
	payload       []byte
	apiKeyID      string
	apiKeySecret  string
	apiKeyCipher  string
	legacyMaster  string
}

// seedLegacySecrets builds a database shaped like a pre-migration production
// store: plaintext app secrets and account credentials, a v1 api key envelope,
// and the legacy api_key_encryption_key master row.
func seedLegacySecrets(t *testing.T, dbPath string) legacySecretFixture {
	t.Helper()
	ctx := context.Background()
	fixture := legacySecretFixture{
		secretName:    "provider_policy",
		secretValue:   "legacy-plaintext-secret",
		userBlob:      []byte("legacy-user-blob\x00binary"),
		payloadFormat: "qoder-pat-v1",
		payload:       []byte(`{"token":"legacy-pat-token"}`),
		apiKeySecret:  "sk_legacy_secret_value",
		legacyMaster:  "legacy-api-key-master-0123456789",
	}
	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("open legacy store: %v", err)
	}
	defer store.Close()

	if err := store.SetSecret(ctx, fixture.secretName, fixture.secretValue); err != nil {
		t.Fatalf("seed app secret: %v", err)
	}
	if err := store.SetSecret(ctx, "api_key_encryption_key", fixture.legacyMaster); err != nil {
		t.Fatalf("seed legacy api key master: %v", err)
	}
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "legacy-account", Provider: "qoder", Region: "global"})
	if err != nil {
		t.Fatalf("create legacy account: %v", err)
	}
	fixture.accountID = account.ID
	if err := store.SaveCredential(ctx, account.ID, "native", accounts.NativeCredential{
		UserBlob: fixture.userBlob, MachineID: "machine-legacy",
	}); err != nil {
		t.Fatalf("seed account credential: %v", err)
	}
	if err := store.SaveCredentialPayload(ctx, account.ID, fixture.payloadFormat, fixture.payload); err != nil {
		t.Fatalf("seed credential payload: %v", err)
	}
	ciphertext, err := accounts.EncryptAPIKeySecret(fixture.apiKeySecret, fixture.legacyMaster)
	if err != nil {
		t.Fatalf("encrypt legacy api key: %v", err)
	}
	fixture.apiKeyCipher = ciphertext
	key, err := store.InsertAPIKey(ctx, accounts.StoredAPIKey{
		Name:             "legacy-key",
		Prefix:           accounts.APIKeyPrefix(fixture.apiKeySecret),
		KeyHash:          accounts.HashAPIKey(fixture.apiKeySecret),
		SecretCiphertext: ciphertext,
		Enabled:          true,
	})
	if err != nil {
		t.Fatalf("seed api key: %v", err)
	}
	fixture.apiKeyID = key.ID
	return fixture
}

type rawSecretState struct {
	appSecret       string
	legacyMaster    string
	credentialBlob  []byte
	payload         []byte
	apiKeyCipher    string
	markerKeyID     string
	markerCompleted bool
}

// queryRawSecretState reads the encrypted columns through a raw SQLite handle,
// bypassing Store so tests can assert what is actually persisted on disk.
func queryRawSecretState(t *testing.T, dbPath, secretName, accountID, apiKeyID string) rawSecretState {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer db.Close()
	return queryRawSecretStateFromDB(t, db, secretName, accountID, apiKeyID)
}

func queryRawSecretStateFromDB(t *testing.T, db *sql.DB, secretName, accountID, apiKeyID string) rawSecretState {
	t.Helper()
	var state rawSecretState
	var err error
	if err := db.QueryRow(`SELECT value FROM app_secrets WHERE name = ?`, secretName).Scan(&state.appSecret); err != nil {
		t.Fatalf("read raw app secret: %v", err)
	}
	err = db.QueryRow(`SELECT value FROM app_secrets WHERE name = 'api_key_encryption_key'`).Scan(&state.legacyMaster)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("read raw legacy api key master: %v", err)
	}
	if err := db.QueryRow(`SELECT user_blob FROM account_credentials WHERE account_id = ?`, accountID).Scan(&state.credentialBlob); err != nil {
		t.Fatalf("read raw account credential: %v", err)
	}
	if err := db.QueryRow(`SELECT payload FROM account_credential_payloads WHERE account_id = ?`, accountID).Scan(&state.payload); err != nil {
		t.Fatalf("read raw credential payload: %v", err)
	}
	if err := db.QueryRow(`SELECT secret_ciphertext FROM api_keys WHERE id = ?`, apiKeyID).Scan(&state.apiKeyCipher); err != nil {
		t.Fatalf("read raw api key: %v", err)
	}
	var keyID, completedAt string
	err = db.QueryRow(`SELECT master_key_id, completed_at FROM secret_migration_state WHERE id = 1`).Scan(&keyID, &completedAt)
	if err == nil {
		state.markerKeyID = keyID
		state.markerCompleted = strings.TrimSpace(completedAt) != ""
	} else if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("read raw migration marker: %v", err)
	}
	return state
}

func assertEncryptedState(t *testing.T, state rawSecretState, fixture legacySecretFixture, prefix string) {
	t.Helper()
	if !strings.HasPrefix(state.appSecret, prefix) {
		t.Errorf("app secret ciphertext = %q, want prefix %q", state.appSecret, prefix)
	}
	if strings.Contains(state.appSecret, fixture.secretValue) {
		t.Errorf("app secret ciphertext leaks plaintext: %q", state.appSecret)
	}
	if state.legacyMaster != "" {
		t.Errorf("legacy api_key_encryption_key still present: %q", state.legacyMaster)
	}
	if !strings.HasPrefix(string(state.credentialBlob), prefix) {
		t.Errorf("credential blob ciphertext = %q, want prefix %q", state.credentialBlob, prefix)
	}
	if bytes.Contains(state.credentialBlob, fixture.userBlob) {
		t.Errorf("credential blob leaks plaintext: %q", state.credentialBlob)
	}
	if !strings.HasPrefix(string(state.payload), prefix) {
		t.Errorf("credential payload ciphertext = %q, want prefix %q", state.payload, prefix)
	}
	if bytes.Contains(state.payload, fixture.payload) {
		t.Errorf("credential payload leaks plaintext: %q", state.payload)
	}
	if !strings.HasPrefix(state.apiKeyCipher, prefix) {
		t.Errorf("api key ciphertext = %q, want prefix %q", state.apiKeyCipher, prefix)
	}
	if strings.Contains(state.apiKeyCipher, fixture.apiKeySecret) {
		t.Errorf("api key ciphertext leaks plaintext: %q", state.apiKeyCipher)
	}
}

func secretBackupFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read backup directory: %v", err)
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && (sqliteBackupNamePattern.MatchString(entry.Name()) || sqliteEncryptedBackupNamePattern.MatchString(entry.Name())) {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names
}

// openSecretBackupSQLite opens either a legacy plaintext .db backup or an
// encrypted .db.enc backup through a temporary decrypted copy, returning the
// read handle and a cleanup function.
func openSecretBackupSQLite(t *testing.T, path string, keyring *secrets.Keyring, dbPath string) (*sql.DB, func()) {
	t.Helper()
	openPath := path
	cleanup := func() {}
	if strings.HasSuffix(path, sqliteEncryptedBackupSuffix) {
		if keyring == nil {
			t.Fatalf("encrypted backup %s opened without keyring", path)
		}
		plainPath, err := decryptSchemaMigrationBackup(path, keyring, schemaMigrationBackupPurpose(dbPath))
		if err != nil {
			t.Fatalf("decrypt backup %s: %v", path, err)
		}
		openPath = plainPath
		cleanup = func() { _ = os.Remove(plainPath) }
	}
	db, err := sql.Open("sqlite", openPath)
	if err != nil {
		cleanup()
		t.Fatalf("open backup sqlite %s: %v", openPath, err)
	}
	return db, func() {
		_ = db.Close()
		cleanup()
	}
}

func verifySecretMigrationEvidenceFile(ctx context.Context, path string, keyring *secrets.Keyring, dbPath string) (sqliteBackupVerification, error) {
	if strings.HasSuffix(path, sqliteEncryptedBackupSuffix) {
		return verifyEncryptedSchemaMigrationBackup(ctx, path, keyring, schemaMigrationBackupPurpose(dbPath))
	}
	return verifySQLiteBackupDetailed(ctx, path)
}

func assertStoreReadsFixture(t *testing.T, store *Store, fixture legacySecretFixture) {
	t.Helper()
	ctx := context.Background()
	got, ok, err := store.GetSecret(ctx, fixture.secretName)
	if err != nil || !ok || got != fixture.secretValue {
		t.Fatalf("GetSecret = %q ok=%v err=%v, want %q", got, ok, err, fixture.secretValue)
	}
	if _, ok, err := store.GetSecret(ctx, "api_key_encryption_key"); err != nil || ok {
		t.Fatalf("legacy api_key_encryption_key still readable: ok=%v err=%v", ok, err)
	}
	credential, err := store.LoadCredential(ctx, fixture.accountID)
	if err != nil || !bytes.Equal(credential.UserBlob, fixture.userBlob) || credential.MachineID != "machine-legacy" {
		t.Fatalf("LoadCredential = %+v err=%v", credential, err)
	}
	format, payload, err := store.LoadCredentialPayload(ctx, fixture.accountID)
	if err != nil || format != fixture.payloadFormat || !bytes.Equal(payload, fixture.payload) {
		t.Fatalf("LoadCredentialPayload = %q %q err=%v", format, payload, err)
	}
	cipher, ok, err := store.GetAPIKeySecret(ctx, fixture.apiKeyID)
	if err != nil || !ok || !strings.HasPrefix(cipher, secrets.VersionPrefix) {
		t.Fatalf("GetAPIKeySecret = %q ok=%v err=%v", cipher, ok, err)
	}
	plain, err := store.DecryptSecret(secretPurposeAPIKey, cipher)
	if err != nil || string(plain) != fixture.apiKeySecret {
		t.Fatalf("DecryptSecret = %q err=%v, want %q", plain, err, fixture.apiKeySecret)
	}
}
func TestOpenStoreWithSecretsMigratesLegacySecrets(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "qoder.db")
	backupDir := filepath.Join(root, "backups")
	fixture := seedLegacySecrets(t, dbPath)

	before := queryRawSecretState(t, dbPath, fixture.secretName, fixture.accountID, fixture.apiKeyID)
	if before.appSecret != fixture.secretValue || before.legacyMaster != fixture.legacyMaster {
		t.Fatalf("legacy app secrets not plaintext before migration: %+v", before)
	}
	if !bytes.Equal(before.credentialBlob, fixture.userBlob) || !bytes.Equal(before.payload, fixture.payload) {
		t.Fatalf("legacy credential fields not plaintext before migration")
	}
	if before.apiKeyCipher != fixture.apiKeyCipher || !secrets.IsLegacyV1([]byte(before.apiKeyCipher)) {
		t.Fatalf("legacy api key ciphertext = %q, want v1 envelope", before.apiKeyCipher)
	}

	ring := testKeyring(t, "master-1", testMasterKey(1), nil)
	store, err := OpenStoreWithSecrets(ctx, dbPath, ring, backupDir)
	if err != nil {
		t.Fatalf("OpenStoreWithSecrets: %v", err)
	}
	defer store.Close()

	assertStoreReadsFixture(t, store, fixture)

	completed, keyID, err := store.secretMigrationMarker(ctx)
	if err != nil || !completed || keyID != "master-1" {
		t.Fatalf("marker completed=%v keyID=%q err=%v", completed, keyID, err)
	}

	after := queryRawSecretState(t, dbPath, fixture.secretName, fixture.accountID, fixture.apiKeyID)
	assertEncryptedState(t, after, fixture, "v2.master-1.")
	if !after.markerCompleted || after.markerKeyID != "master-1" {
		t.Fatalf("raw marker = %+v", after)
	}
	record, err := store.loadSecretMigrationRecord(ctx)
	if err != nil {
		t.Fatalf("load migration record: %v", err)
	}
	if !record.Completed || record.MasterKeyID != "master-1" || record.BackupPath == "" ||
		len(record.BackupSHA256) != 64 || record.BackupQuickCheck != "ok" ||
		record.BackupVerifiedAt == "" || record.MinCompatibleVersion != secretEnvelopeMinCompatibleVersion {
		t.Fatalf("migration metadata = %+v", record)
	}
	verification, err := verifySecretMigrationEvidenceFile(ctx, record.BackupPath, ring, dbPath)
	if err != nil || verification.SHA256 != record.BackupSHA256 || verification.QuickCheck != "ok" {
		t.Fatalf("recorded backup verification = %+v err=%v", verification, err)
	}

	// The backup is created before the rewrite and holds the pre-migration
	// snapshot encrypted at rest; plaintext bytes must not appear on disk.
	backups := secretBackupFiles(t, backupDir)
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want exactly 1", backups)
	}
	backupPath := filepath.Join(backupDir, backups[0])
	if !strings.HasSuffix(backupPath, sqliteEncryptedBackupSuffix) {
		t.Fatalf("pre-migration backup is not encrypted: %s", backupPath)
	}
	backupRaw, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range [][]byte{[]byte(fixture.secretValue), fixture.userBlob, fixture.payload} {
		if len(marker) > 0 && bytes.Contains(backupRaw, marker) {
			t.Fatalf("encrypted backup leaks plaintext marker %q", marker)
		}
	}
	backupDB, closeBackup := openSecretBackupSQLite(t, backupPath, ring, dbPath)
	defer closeBackup()
	backupState := queryRawSecretStateFromDB(t, backupDB, fixture.secretName, fixture.accountID, fixture.apiKeyID)
	if backupState.appSecret != fixture.secretValue || backupState.legacyMaster != fixture.legacyMaster {
		t.Fatalf("backup app secrets = %+v, want pre-migration plaintext", backupState)
	}
	if !bytes.Equal(backupState.credentialBlob, fixture.userBlob) || !bytes.Equal(backupState.payload, fixture.payload) {
		t.Fatalf("backup credential fields are not pre-migration plaintext")
	}
	if backupState.apiKeyCipher != fixture.apiKeyCipher {
		t.Fatalf("backup api key ciphertext = %q, want %q", backupState.apiKeyCipher, fixture.apiKeyCipher)
	}
	if backupState.markerCompleted {
		t.Fatal("backup unexpectedly contains a completed migration marker")
	}

	// Reopening an already-migrated database is idempotent: no second backup
	// and no ciphertext rewrite.
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	reopened, err := OpenStoreWithSecrets(ctx, dbPath, ring, backupDir)
	if err != nil {
		t.Fatalf("second OpenStoreWithSecrets: %v", err)
	}
	defer reopened.Close()
	if got := secretBackupFiles(t, backupDir); len(got) != 1 {
		t.Fatalf("idempotent reopen created another backup: %v", got)
	}
	reopenedState := queryRawSecretState(t, dbPath, fixture.secretName, fixture.accountID, fixture.apiKeyID)
	if reopenedState.appSecret != after.appSecret || !bytes.Equal(reopenedState.credentialBlob, after.credentialBlob) ||
		!bytes.Equal(reopenedState.payload, after.payload) || reopenedState.apiKeyCipher != after.apiKeyCipher {
		t.Fatal("idempotent reopen rewrote ciphertexts")
	}
	assertStoreReadsFixture(t, reopened, fixture)
}

func TestSecretMigrationErasesPlaintextFromLiveDatabaseFiles(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "qoder.db")
	backupDir := filepath.Join(root, "backups")
	fixture := seedLegacySecrets(t, dbPath)
	ring := testKeyring(t, "master-1", testMasterKey(1), nil)
	store, err := OpenStoreWithSecrets(ctx, dbPath, ring, backupDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	markers := [][]byte{
		[]byte(fixture.secretValue), []byte(fixture.legacyMaster), fixture.userBlob,
		fixture.payload, []byte(fixture.apiKeySecret),
	}
	for _, path := range []string{dbPath, dbPath + "-wal"} {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		for _, marker := range markers {
			if len(marker) > 0 && bytes.Contains(data, marker) {
				t.Fatalf("live sqlite file %s still contains plaintext marker %q", path, marker)
			}
		}
	}
}

func TestMigrateCredentialPayloadsPreservesEveryFormatForSameAccount(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "qoder.db")
	backupDir := filepath.Join(root, "backups")

	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("open legacy store: %v", err)
	}
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "multi-format", Provider: "qoder", Region: "global"})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	// The shipped schema keys this table by account_id alone, but the
	// migration must still be correct when an account can hold one payload per
	// format. Rebuild the table with the composite key to exercise that shape.
	if _, err := store.db.ExecContext(ctx, `DROP TABLE account_credential_payloads`); err != nil {
		t.Fatalf("drop payload table: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `
CREATE TABLE account_credential_payloads (
  account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  format TEXT NOT NULL,
  payload BLOB NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (account_id, format)
)`); err != nil {
		t.Fatalf("recreate payload table: %v", err)
	}
	payloads := map[string][]byte{
		"qoder-pat-v1":    []byte("plaintext-pat-payload"),
		"qoder-native-v1": []byte("plaintext-native-payload"),
	}
	now := formatTime(time.Now().UTC())
	for format, payload := range payloads {
		if _, err := store.db.ExecContext(ctx, `
INSERT INTO account_credential_payloads (account_id, format, payload, updated_at) VALUES (?, ?, ?, ?)`,
			account.ID, format, payload, now); err != nil {
			t.Fatalf("insert payload %q: %v", format, err)
		}
	}
	// Exercise the pre-release drift path: the table already has the composite
	// key, but migration 047's bookkeeping row is absent.
	if _, err := store.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE filename = '047_credential_payload_composite_key.sql'`); err != nil {
		t.Fatalf("remove 047 migration record: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close legacy store: %v", err)
	}

	ring := testKeyring(t, "master-1", testMasterKey(1), nil)
	secure, err := OpenStoreWithSecrets(ctx, dbPath, ring, backupDir)
	if err != nil {
		t.Fatalf("OpenStoreWithSecrets: %v", err)
	}
	defer secure.Close()

	for format, want := range payloads {
		var sealed []byte
		if err := secure.db.QueryRowContext(ctx, `SELECT payload FROM account_credential_payloads WHERE account_id = ? AND format = ?`, account.ID, format).Scan(&sealed); err != nil {
			t.Fatalf("read migrated payload %q: %v", format, err)
		}
		if !strings.HasPrefix(string(sealed), "v2.master-1.") {
			t.Fatalf("payload %q was not sealed: %q", format, sealed)
		}
		purpose := credentialPayloadPurpose(account.ID, format)
		plain, err := secure.DecryptSecret(purpose, string(sealed))
		if err != nil || string(plain) != string(want) {
			t.Fatalf("payload %q decrypt = %q err=%v, want %q", format, plain, err, want)
		}
	}
	if err := secure.verifyEncryptedSecrets(ctx); err != nil {
		t.Fatalf("verify encrypted secrets: %v", err)
	}
}

func TestOpenStoreWithSecretsRejectsWrongMasterKey(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "qoder.db")
	backupDir := filepath.Join(root, "backups")
	fixture := seedLegacySecrets(t, dbPath)

	rightRing := testKeyring(t, "master-1", testMasterKey(1), nil)
	store, err := OpenStoreWithSecrets(ctx, dbPath, rightRing, backupDir)
	if err != nil {
		t.Fatalf("initial migration: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close migrated store: %v", err)
	}

	wrongSameID := testKeyring(t, "master-1", testMasterKey(9), nil)
	if _, err := OpenStoreWithSecrets(ctx, dbPath, wrongSameID, backupDir); err == nil {
		t.Fatal("wrong key bytes with matching key id must fail startup")
	}
	wrongID := testKeyring(t, "master-2", testMasterKey(9), nil)
	if _, err := OpenStoreWithSecrets(ctx, dbPath, wrongID, backupDir); err == nil {
		t.Fatal("unknown active key id without rotation key must fail startup")
	}
	if backups := secretBackupFiles(t, backupDir); len(backups) != 1 {
		t.Fatalf("failed key verification must not create additional backups: %v", backups)
	}

	// A store holding a wrong keyring must fail closed: it cannot decrypt, and
	// it must not fall back to treating ciphertext as plaintext.
	rawStore, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("open raw store: %v", err)
	}
	rawStore.secrets = wrongSameID
	if _, _, err := rawStore.GetSecret(ctx, fixture.secretName); err == nil {
		t.Fatal("GetSecret succeeded with wrong key")
	}
	if _, err := rawStore.LoadCredential(ctx, fixture.accountID); err == nil {
		t.Fatal("LoadCredential succeeded with wrong key")
	}
	if _, _, err := rawStore.LoadCredentialPayload(ctx, fixture.accountID); err == nil {
		t.Fatal("LoadCredentialPayload succeeded with wrong key")
	}
	cipher, ok, err := rawStore.GetAPIKeySecret(ctx, fixture.apiKeyID)
	if err != nil || !ok {
		t.Fatalf("raw GetAPIKeySecret = %q ok=%v err=%v", cipher, ok, err)
	}
	if _, err := rawStore.DecryptSecret(secretPurposeAPIKey, cipher); err == nil {
		t.Fatal("DecryptSecret succeeded with wrong key")
	}
	if err := rawStore.Close(); err != nil {
		t.Fatalf("close raw store: %v", err)
	}

	// Failed startup attempts must leave the database readable with the right key.
	reopened, err := OpenStoreWithSecrets(ctx, dbPath, rightRing, backupDir)
	if err != nil {
		t.Fatalf("reopen with right key: %v", err)
	}
	defer reopened.Close()
	assertStoreReadsFixture(t, reopened, fixture)
}

func TestOpenStoreWithSecretsRejectsIncompleteMigrationEvidence(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "qoder.db")
	backupDir := filepath.Join(root, "backups")
	_ = seedLegacySecrets(t, dbPath)
	ring := testKeyring(t, "master-1", testMasterKey(1), nil)
	store, err := OpenStoreWithSecrets(ctx, dbPath, ring, backupDir)
	if err != nil {
		t.Fatalf("initial migration: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE secret_migration_state SET backup_quick_check = '', backup_sha256 = '' WHERE id = 1`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStoreWithSecrets(ctx, dbPath, ring, backupDir); err == nil {
		t.Fatal("completed migration with missing backup evidence must fail closed")
	}
}
func TestSecretMigrationFailureRollsBackAndReportsBackup(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "qoder.db")
	backupDir := filepath.Join(root, "backups")

	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("open legacy store: %v", err)
	}
	if err := store.SetSecret(ctx, "good-secret", "plaintext-good-secret"); err != nil {
		t.Fatalf("seed good secret: %v", err)
	}
	broken, err := store.InsertAPIKey(ctx, accounts.StoredAPIKey{
		Name:             "broken-key",
		Prefix:           "sk_broken",
		KeyHash:          accounts.HashAPIKey("sk_broken"),
		SecretCiphertext: "not-a-recognized-ciphertext",
		Enabled:          true,
	})
	if err != nil {
		t.Fatalf("seed broken api key: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close legacy store: %v", err)
	}

	ring := testKeyring(t, "master-1", testMasterKey(1), nil)
	_, err = OpenStoreWithSecrets(ctx, dbPath, ring, backupDir)
	if err == nil {
		t.Fatal("migration with an unrecognized api key ciphertext must fail")
	}
	backups := secretBackupFiles(t, backupDir)
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want exactly 1", backups)
	}
	backupPath := filepath.Join(backupDir, backups[0])
	if !strings.Contains(err.Error(), backupPath) {
		t.Fatalf("migration error %q does not mention backup path %q", err, backupPath)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer db.Close()
	var appSecret string
	if err := db.QueryRow(`SELECT value FROM app_secrets WHERE name = 'good-secret'`).Scan(&appSecret); err != nil {
		t.Fatalf("read app secret after failed migration: %v", err)
	}
	if appSecret != "plaintext-good-secret" {
		t.Fatalf("app secret after failed migration = %q, want rolled-back plaintext", appSecret)
	}
	var markerCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM secret_migration_state`).Scan(&markerCount); err != nil {
		t.Fatalf("count marker rows: %v", err)
	}
	if markerCount != 0 {
		t.Fatalf("marker rows after failed migration = %d, want 0", markerCount)
	}
	var apiKeyCipher string
	if err := db.QueryRow(`SELECT secret_ciphertext FROM api_keys WHERE id = ?`, broken.ID).Scan(&apiKeyCipher); err != nil {
		t.Fatalf("read api key after failed migration: %v", err)
	}
	if apiKeyCipher != "not-a-recognized-ciphertext" {
		t.Fatalf("api key ciphertext after failed migration = %q", apiKeyCipher)
	}

	backupDB, closeBackup := openSecretBackupSQLite(t, backupPath, ring, dbPath)
	defer closeBackup()
	var backupSecret string
	if err := backupDB.QueryRow(`SELECT value FROM app_secrets WHERE name = 'good-secret'`).Scan(&backupSecret); err != nil {
		t.Fatalf("read backup app secret: %v", err)
	}
	if backupSecret != "plaintext-good-secret" {
		t.Fatalf("backup app secret = %q, want pre-migration plaintext", backupSecret)
	}
}

func TestSecretMigrationRequiresWritableBackupDirectory(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "qoder.db")
	fixture := seedLegacySecrets(t, dbPath)
	ring := testKeyring(t, "master-1", testMasterKey(1), nil)

	if _, err := OpenStoreWithSecrets(ctx, dbPath, ring, ""); err == nil || !strings.Contains(err.Error(), "backup directory required") {
		t.Fatalf("empty backup directory error = %v", err)
	}
	blocker := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
	backupDir := filepath.Join(blocker, "backups")
	if _, err := OpenStoreWithSecrets(ctx, dbPath, ring, backupDir); err == nil || !strings.Contains(err.Error(), backupDir) {
		t.Fatalf("backup failure error = %v, want backup directory %q", err, backupDir)
	}

	state := queryRawSecretState(t, dbPath, fixture.secretName, fixture.accountID, fixture.apiKeyID)
	if state.appSecret != fixture.secretValue {
		t.Fatalf("app secret changed without a verified backup: %q", state.appSecret)
	}
	if state.markerCompleted {
		t.Fatal("migration marker was written without a backup")
	}
}

func TestMigrateSecretsRewrapsToNewActiveKeyAfterRotation(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "qoder.db")
	backupDir := filepath.Join(root, "backups")
	fixture := seedLegacySecrets(t, dbPath)

	oldKey := testMasterKey(1)
	newKey := testMasterKey(2)
	oldRing := testKeyring(t, "master-old", oldKey, nil)
	store, err := OpenStoreWithSecrets(ctx, dbPath, oldRing, backupDir)
	if err != nil {
		t.Fatalf("initial migration: %v", err)
	}
	oldState := queryRawSecretState(t, dbPath, fixture.secretName, fixture.accountID, fixture.apiKeyID)
	assertEncryptedState(t, oldState, fixture, "v2.master-old.")
	if oldState.markerKeyID != "master-old" {
		t.Fatalf("marker key id = %q, want master-old", oldState.markerKeyID)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	rotatedRing := testKeyring(t, "master-new", newKey, map[string][]byte{"master-old": oldKey})
	rotationBackupDir := filepath.Join(root, "backups-rotation")
	rotated, err := OpenStoreWithSecrets(ctx, dbPath, rotatedRing, rotationBackupDir)
	if err != nil {
		t.Fatalf("rotation OpenStoreWithSecrets: %v", err)
	}
	defer rotated.Close()
	newState := queryRawSecretState(t, dbPath, fixture.secretName, fixture.accountID, fixture.apiKeyID)
	assertEncryptedState(t, newState, fixture, "v2.master-new.")
	if !newState.markerCompleted || newState.markerKeyID != "master-new" {
		t.Fatalf("marker after rotation = %+v, want master-new", newState)
	}
	if newState.appSecret == oldState.appSecret || bytes.Equal(newState.credentialBlob, oldState.credentialBlob) ||
		bytes.Equal(newState.payload, oldState.payload) || newState.apiKeyCipher == oldState.apiKeyCipher {
		t.Fatal("rotation left old ciphertexts unchanged")
	}
	assertStoreReadsFixture(t, rotated, fixture)

	backups := secretBackupFiles(t, rotationBackupDir)
	if len(backups) != 1 {
		t.Fatalf("rotation backups = %v, want exactly 1", backups)
	}
	rotationBackupDB, closeRotationBackup := openSecretBackupSQLite(t, filepath.Join(rotationBackupDir, backups[0]), rotatedRing, dbPath)
	defer closeRotationBackup()
	backupState := queryRawSecretStateFromDB(t, rotationBackupDB, fixture.secretName, fixture.accountID, fixture.apiKeyID)
	assertEncryptedState(t, backupState, fixture, "v2.master-old.")
	if backupState.markerKeyID != "master-old" {
		t.Fatalf("rotation backup marker = %q, want master-old", backupState.markerKeyID)
	}
	if err := rotated.Close(); err != nil {
		t.Fatalf("close rotated store: %v", err)
	}

	// After the rewrap the new key alone must open the database. This is what
	// allows the old rotation key to be retired from the host.
	newOnlyRing := testKeyring(t, "master-new", newKey, nil)
	newOnly, err := OpenStoreWithSecrets(ctx, dbPath, newOnlyRing, rotationBackupDir)
	if err != nil {
		t.Fatalf("open with new key only: %v", err)
	}
	if got := secretBackupFiles(t, rotationBackupDir); len(got) != 1 {
		t.Fatalf("idempotent open with new key created backup: %v", got)
	}
	assertStoreReadsFixture(t, newOnly, fixture)
	if err := newOnly.Close(); err != nil {
		t.Fatalf("close new-only store: %v", err)
	}

	// The retired key must no longer be accepted.
	if _, err := OpenStoreWithSecrets(ctx, dbPath, oldRing, rotationBackupDir); err == nil {
		t.Fatal("old key alone must not open a rewrapped database")
	}
}
func TestMigrateSecretsRewrapRollsBackOnFailure(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "qoder.db")
	backupDir := filepath.Join(root, "backups")
	fixture := seedLegacySecrets(t, dbPath)

	oldKey := testMasterKey(1)
	newKey := testMasterKey(2)
	oldRing := testKeyring(t, "master-old", oldKey, nil)
	store, err := OpenStoreWithSecrets(ctx, dbPath, oldRing, backupDir)
	if err != nil {
		t.Fatalf("initial migration: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	oldState := queryRawSecretState(t, dbPath, fixture.secretName, fixture.accountID, fixture.apiKeyID)

	// Fail the api-key update after app secrets, credentials and payloads were
	// already rewritten inside the rewrap transaction. The whole transaction
	// must roll back.
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if _, err := db.Exec(`CREATE TRIGGER fail_api_key_rewrap BEFORE UPDATE OF secret_ciphertext ON api_keys BEGIN SELECT RAISE(ABORT, 'forced rewrap failure'); END`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw sqlite: %v", err)
	}

	rotatedRing := testKeyring(t, "master-new", newKey, map[string][]byte{"master-old": oldKey})
	rotationBackupDir := filepath.Join(root, "backups-rotation")
	_, err = OpenStoreWithSecrets(ctx, dbPath, rotatedRing, rotationBackupDir)
	if err == nil {
		t.Fatal("rewrap must fail when the api key update aborts")
	}
	backups := secretBackupFiles(t, rotationBackupDir)
	if len(backups) != 1 {
		t.Fatalf("rewrap backups = %v, want exactly 1", backups)
	}
	backupPath := filepath.Join(rotationBackupDir, backups[0])
	if !strings.Contains(err.Error(), backupPath) {
		t.Fatalf("rewrap error %q does not mention backup path %q", err, backupPath)
	}

	rolledBack := queryRawSecretState(t, dbPath, fixture.secretName, fixture.accountID, fixture.apiKeyID)
	assertEncryptedState(t, rolledBack, fixture, "v2.master-old.")
	if rolledBack.appSecret != oldState.appSecret || !bytes.Equal(rolledBack.credentialBlob, oldState.credentialBlob) ||
		!bytes.Equal(rolledBack.payload, oldState.payload) || rolledBack.apiKeyCipher != oldState.apiKeyCipher {
		t.Fatal("failed rewrap changed ciphertexts instead of rolling back")
	}
	if !rolledBack.markerCompleted || rolledBack.markerKeyID != "master-old" {
		t.Fatalf("marker after failed rewrap = %+v, want master-old", rolledBack)
	}

	// Remove the injected fault; retrying with the same keyring must succeed.
	db, err = sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("reopen raw sqlite: %v", err)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_api_key_rewrap`); err != nil {
		t.Fatalf("drop failure trigger: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw sqlite: %v", err)
	}
	rotated, err := OpenStoreWithSecrets(ctx, dbPath, rotatedRing, rotationBackupDir)
	if err != nil {
		t.Fatalf("retry rewrap after removing trigger: %v", err)
	}
	defer rotated.Close()
	after := queryRawSecretState(t, dbPath, fixture.secretName, fixture.accountID, fixture.apiKeyID)
	assertEncryptedState(t, after, fixture, "v2.master-new.")
	if after.markerKeyID != "master-new" {
		t.Fatalf("marker after retry = %q, want master-new", after.markerKeyID)
	}
}

func TestSecureStoreNewWritesNeverPersistPlaintext(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "qoder.db")
	backupDir := filepath.Join(root, "backups")
	ring := testKeyring(t, "master-1", testMasterKey(1), nil)
	store, err := OpenStoreWithSecrets(ctx, dbPath, ring, backupDir)
	if err != nil {
		t.Fatalf("open secure store: %v", err)
	}
	defer store.Close()

	const appSecret = "fresh-plaintext-app-secret"
	if err := store.SetSecret(ctx, "fresh-secret", appSecret); err != nil {
		t.Fatalf("set fresh secret: %v", err)
	}
	if err := store.SetSecretOrEmpty(ctx, "fresh-empty", ""); err != nil {
		t.Fatalf("set empty secret: %v", err)
	}

	account, err := store.Create(ctx, accounts.CreateAccount{Name: "fresh-account", Provider: "qoder", Region: "global"})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	userBlob := []byte("fresh-credential-blob")
	if err := store.SaveCredential(ctx, account.ID, "native", accounts.NativeCredential{
		UserBlob: userBlob, MachineID: "machine-fresh",
	}); err != nil {
		t.Fatalf("save credential: %v", err)
	}
	payload := []byte(`{"token":"fresh-pat-token"}`)
	if err := store.SaveCredentialPayload(ctx, account.ID, "qoder-pat-v1", payload); err != nil {
		t.Fatalf("save credential payload: %v", err)
	}
	const apiKeySecret = "sk_fresh_secret_value"
	sealedAPIKey, err := store.EncryptSecret(secretPurposeAPIKey, []byte(apiKeySecret))
	if err != nil {
		t.Fatalf("encrypt api key secret: %v", err)
	}
	key, err := store.InsertAPIKey(ctx, accounts.StoredAPIKey{
		Name:             "fresh-key",
		Prefix:           accounts.APIKeyPrefix(apiKeySecret),
		KeyHash:          accounts.HashAPIKey(apiKeySecret),
		SecretCiphertext: sealedAPIKey,
		Enabled:          true,
	})
	if err != nil {
		t.Fatalf("insert api key: %v", err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer db.Close()
	var appValue, emptyValue, apiCipher string
	var credBlob, payloadBlob []byte
	if err := db.QueryRow(`SELECT value FROM app_secrets WHERE name = 'fresh-secret'`).Scan(&appValue); err != nil {
		t.Fatalf("read raw fresh secret: %v", err)
	}
	if err := db.QueryRow(`SELECT value FROM app_secrets WHERE name = 'fresh-empty'`).Scan(&emptyValue); err != nil {
		t.Fatalf("read raw empty secret: %v", err)
	}
	if err := db.QueryRow(`SELECT user_blob FROM account_credentials WHERE account_id = ?`, account.ID).Scan(&credBlob); err != nil {
		t.Fatalf("read raw credential: %v", err)
	}
	if err := db.QueryRow(`SELECT payload FROM account_credential_payloads WHERE account_id = ?`, account.ID).Scan(&payloadBlob); err != nil {
		t.Fatalf("read raw payload: %v", err)
	}
	if err := db.QueryRow(`SELECT secret_ciphertext FROM api_keys WHERE id = ?`, key.ID).Scan(&apiCipher); err != nil {
		t.Fatalf("read raw api key: %v", err)
	}

	for name, value := range map[string]string{
		"app secret":       appValue,
		"empty app secret": emptyValue,
		"credential":       string(credBlob),
		"payload":          string(payloadBlob),
		"api key":          apiCipher,
	} {
		if !strings.HasPrefix(value, "v2.master-1.") {
			t.Errorf("%s is not a v2 envelope: %q", name, value)
		}
	}
	if strings.Contains(appValue, appSecret) || bytes.Contains(credBlob, userBlob) ||
		bytes.Contains(payloadBlob, payload) || strings.Contains(apiCipher, apiKeySecret) {
		t.Fatal("raw sqlite row contains plaintext secret material")
	}

	got, ok, err := store.GetSecret(ctx, "fresh-secret")
	if err != nil || !ok || got != appSecret {
		t.Fatalf("GetSecret fresh = %q ok=%v err=%v", got, ok, err)
	}
	empty, ok, err := store.GetSecret(ctx, "fresh-empty")
	if err != nil || !ok || empty != "" {
		t.Fatalf("GetSecret empty = %q ok=%v err=%v", empty, ok, err)
	}
	credential, err := store.LoadCredential(ctx, account.ID)
	if err != nil || !bytes.Equal(credential.UserBlob, userBlob) {
		t.Fatalf("LoadCredential = %+v err=%v", credential, err)
	}
	format, gotPayload, err := store.LoadCredentialPayload(ctx, account.ID)
	if err != nil || format != "qoder-pat-v1" || !bytes.Equal(gotPayload, payload) {
		t.Fatalf("LoadCredentialPayload = %q %q err=%v", format, gotPayload, err)
	}
	cipher, ok, err := store.GetAPIKeySecret(ctx, key.ID)
	if err != nil || !ok {
		t.Fatalf("GetAPIKeySecret ok=%v err=%v", ok, err)
	}
	plain, err := store.DecryptSecret(secretPurposeAPIKey, cipher)
	if err != nil || string(plain) != apiKeySecret {
		t.Fatalf("DecryptSecret = %q err=%v", plain, err)
	}
}

func TestRestoreSecretMigrationBackupRestoresVerifiedSnapshot(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "qoder.db")
	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSecret(ctx, "restore-secret", "before-backup"); err != nil {
		t.Fatal(err)
	}
	backup, verification, err := store.createVerifiedBackup(ctx, filepath.Join(root, "backups"), 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSecret(ctx, "restore-secret", "after-backup"); err != nil {
		t.Fatal(err)
	}
	if err := store.restoreSecretMigrationBackup(ctx, secretMigrationBackup{
		Path: backup.Path, SHA256: verification.SHA256, QuickCheck: verification.QuickCheck,
	}); err != nil {
		t.Fatalf("restore backup: %v", err)
	}
	got, ok, err := store.GetSecret(ctx, "restore-secret")
	if err != nil || !ok || got != "before-backup" {
		t.Fatalf("restored secret = %q ok=%v err=%v, want before-backup", got, ok, err)
	}
}

func TestOpenStoreWithSecretsRejectsTamperedOrMissingRecordedBackupFile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tamper func(t *testing.T, ctx context.Context, dbPath string, store *Store)
	}{
		{
			name: "sha256 mismatch",
			tamper: func(t *testing.T, ctx context.Context, _ string, store *Store) {
				t.Helper()
				if _, err := store.db.ExecContext(ctx, `UPDATE secret_migration_state SET backup_sha256 = ? WHERE id = 1`, strings.Repeat("0", 64)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "backup file missing",
			tamper: func(t *testing.T, _ context.Context, _ string, store *Store) {
				t.Helper()
				record, err := store.loadSecretMigrationRecord(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(record.BackupPath); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			dbPath := filepath.Join(root, "qoder.db")
			backupDir := filepath.Join(root, "backups")
			_ = seedLegacySecrets(t, dbPath)
			ring := testKeyring(t, "master-1", testMasterKey(1), nil)
			store, err := OpenStoreWithSecrets(ctx, dbPath, ring, backupDir)
			if err != nil {
				t.Fatal(err)
			}
			tc.tamper(t, ctx, dbPath, store)
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			if reopened, err := OpenStoreWithSecrets(ctx, dbPath, ring, backupDir); err == nil {
				_ = reopened.Close()
				t.Fatal("startup accepted tampered or missing migration backup evidence")
			}
		})
	}
}

func TestSecureStoreBackupsAndPruningContainNoPlaintextSecrets(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "qoder.db")
	backupDir := filepath.Join(root, "backups")
	fixture := seedLegacySecrets(t, dbPath)
	ring := testKeyring(t, "master-1", testMasterKey(1), nil)
	store, err := OpenStoreWithSecrets(ctx, dbPath, ring, backupDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSecret(ctx, "proxy_api_key", "console-key-plaintext-123456"); err != nil {
		t.Fatal(err)
	}
	// Plant legacy cutover plaintext residue that predates the current naming
	// convention; the next secure backup prune must remove it.
	residue := filepath.Join(backupDir, "qoder.db.pre-legacy-cutover")
	if err := os.WriteFile(residue, []byte(fixture.userBlob), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		time.Sleep(2 * time.Millisecond)
		if _, err := store.Backup(ctx, backupDir, 2); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	kept := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), "qoder.db.pre-") {
			t.Fatalf("deploy cutover plaintext residue survived pruning: %s", entry.Name())
		}
		kept++
		raw, err := os.ReadFile(filepath.Join(backupDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, marker := range [][]byte{fixture.userBlob, fixture.payload, []byte("console-key-plaintext-123456")} {
			if bytes.Contains(raw, marker) {
				t.Fatalf("backup %s contains plaintext secret", entry.Name())
			}
		}
	}
	if kept > 2 {
		t.Fatalf("backup retention kept %d files, want <= 2", kept)
	}
}

func TestPruneSQLiteBackupsPrunesEncryptedSnapshotsTogether(t *testing.T) {
	dir := t.TempDir()
	files := []string{
		"qoder-20261220T010203.000000000Z.db",
		"qoder-20261221T010203.000000000Z.db.enc",
		"qoder-20261222T010203.000000000Z.db",
	}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("snapshot"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := pruneSQLiteBackups(dir, 1); err != nil {
		t.Fatal(err)
	}
	for _, name := range files[:2] {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("old backup %s was not pruned with mixed formats", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, files[2])); err != nil {
		t.Fatalf("newest backup missing: %v", err)
	}
}
