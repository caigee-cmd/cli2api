package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"github.com/caigee-cmd/cli2api/internal/accounts"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestStoreBackupCreatesConsistentSQLiteSnapshot(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := OpenStore(filepath.Join(root, "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	account, err := store.Create(ctx, accounts.CreateAccount{Name: "Primary", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCredential(ctx, account.ID, "native", accounts.NativeCredential{
		UserBlob: []byte("encrypted-user"), MachineID: "machine-1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSecret(ctx, "proxy_api_key", "secret-value"); err != nil {
		t.Fatal(err)
	}

	backup, err := store.Backup(ctx, filepath.Join(root, "backups"), 5)
	if err != nil {
		t.Fatal(err)
	}
	if backup.Path == "" || backup.Name == "" {
		t.Fatalf("backup = %+v", backup)
	}
	info, err := os.Stat(backup.Path)
	if err != nil {
		t.Fatal(err)
	}
	// Windows reports synthesized permission bits instead of Unix modes; the
	// 0600 contract is enforced by os.Chmod on Unix hosts.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode = %o, want 600", info.Mode().Perm())
	}

	db, err := sql.Open("sqlite", backup.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var accountCount int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM accounts WHERE id = ?", account.ID).Scan(&accountCount); err != nil {
		t.Fatal(err)
	}
	if accountCount != 1 {
		t.Fatalf("account count = %d", accountCount)
	}
	var secret string
	if err := db.QueryRowContext(ctx, "SELECT value FROM app_secrets WHERE name = 'proxy_api_key'").Scan(&secret); err != nil {
		t.Fatal(err)
	}
	if secret != "secret-value" {
		t.Fatalf("secret = %q", secret)
	}

	verification, err := verifySQLiteBackupDetailed(ctx, backup.Path)
	if err != nil {
		t.Fatalf("verify backup: %v", err)
	}
	raw, err := os.ReadFile(backup.Path)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	if verification.SHA256 != hex.EncodeToString(digest[:]) {
		t.Fatalf("backup sha256 = %q, want %x", verification.SHA256, digest)
	}
	if verification.QuickCheck != "ok" || verification.Size != int64(len(raw)) {
		t.Fatalf("backup verification = %+v, size=%d", verification, len(raw))
	}
}

func TestPublishedMigrationsKeepOrderedFilenameAndSQLDigest(t *testing.T) {
	want := []struct {
		filename string
		checksum string
	}{
		{"001_initial_schema.sql", "c4a754531f1842133eb8deed76f89a2416df84b3ca50428f300327dea7032072"},
		{"002_normalize_model_settings.sql", "0a498995252285ab7ff7ba7d0be07a174e74ef5cbdc65b19a5d2782a8849afa5"},
		{"003_account_providers.sql", "24bfa90f6d2022daa4c5afaba8b99ab58092e97675565962ad2029b822251e45"},
		{"004_request_logs.sql", "726ad8cc20408b8974afbbaa8be3c5a1da99815fef65e290a323013074302caf"},
		{"005_account_drop_system_prompt.sql", "364e363ca8689d9c4ada8bc67e724680c3631ad231ac6da8c3d62328318f86ca"},
		{"006_request_log_provider.sql", requestLogProviderChecksum},
		{"007_provider_model_settings.sql", providerModelSettingsChecksum},
		{"008_api_keys.sql", "6f203268ddecdb1d94c2b58e7c6e2ead750d96bafd8d82839814f645a5c7dbd5"},
		{"009_provider_model_reasoning.sql", "98679b669666db6844fec8c761ad6251fecc05ec2945fc65c286958f918d6eb1"},
		{"010_workbuddy_auto_checkin.sql", "3e74bb499322e90102fc19d13781294effb872d27390309e5dd5399ad7e45ca0"},
		{"011_account_cooldowns.sql", "8dbf7b362dff4d4ea9f87f12d7534cc441f7b1b1158d6ac2380c1ad14dff8aa1"},
		{"012_account_cooldown_model_kind.sql", "a448c3433adfa82606a9deef93d25bfe086745fbc67c1c91845a27b4597f4261"},
		{"013_checkin_records.sql", "378a9abe2aa3ef82bd7cd3f2422bfced951c3ee5857b1bb25a50204df59947f4"},
		{"014_request_log_routing.sql", "a9f4cb61c312641c09d4cf32c83b03682b52258b0f30a10092a26a4c0f245a68"},
		{"015_account_quota_state.sql", "fb8c8bf9b072b7c0b69368067b0439c40764801055e19aa820beddd150fbcaad"},
		{"016_request_stream_diagnostics.sql", "9bc9ac985096ad1ffb5921f314b62a47b03c72cdd9f875b645e1be8c8996bf82"},
		{"017_request_message_shape.sql", "2d705b35b5a316e1f77e00de4f16c59cb0e3893da4f14f8aeb5a60b18765340e"},
		{"018_workbuddy_checkin_time.sql", "b0568fd514bc9462e2bf85d35210fdee6726d498fba84908766d9353aafdd5f6"},
		{"019_account_proxy.sql", "7d27f4b71568d285bea46459bb3e5718c97f842b12149e1922fce7502b68ff6e"},
		{"020_request_usage_details.sql", "ddc2881cd29c84eb7652a9243b05fc22485e8fc3ffcad9f3879b7dcea9e15022"},
		{"021_provider_checkin.sql", "101411f323d3f8d6ba281f2112952e28d766e770c9ee2fd821d81935e7e1db3c"},
		{"022_request_log_reasoning.sql", "8231dd052e324f6905c483457f90f977170c75bb93eb867823f994a89407890e"},
		{"023_account_model_routing.sql", "32851d2d116b7c5672956d6ea6467eaf84c86276742502643acc6ba672c1f264"},
		{"024_trae_keep_system_prompt.sql", "69c46ca8a4d4d820b75e77e975831efa1477e3a3efe84e31feb2a298c0875a3d"},
		{"025_request_log_api_key.sql", "1b02ba3388fc88de4263419e1b1a8fd97839e67587f2cdf1c0ec7560bd2386f1"},
		{"026_request_log_detail_expiry.sql", "1467d6c863355f451c2268ef6062cd27fa4870141230697ed778996ca6a16a95"},
		{"027_api_key_max_inflight.sql", "f5e5f592718579aa077c2f6cbd89e73a7da78e6ec0f009c183168acef43e2242"},
		{"028_account_credit_floor.sql", "1d0ce27561c054e36e0bacd6a8eb49ae8e58fb28835461f545f0ffab74272416"},
		{"029_account_percent_floor.sql", "cf4c2790ca5f4dc1d95c8f7446fe87a5b35f8d5e7571b7b2b297c6b5112a0587"},
		{"030_api_key_model_aggregation.sql", "373fe14496053692251b5260b8ad4daef4af0fd5105e461efdd37bf9639a79d1"},
		{"031_aggregations.sql", "3edaa45d50fe907d4ace839297d0264ad199ae19de97f007f248c6301239f928"},
		{"032_aggregation_member_account.sql", "2e24df6d7363faf5f383887d589ab47bf2f0398f1e30338812066587dbf0ea01"},
		{"033_account_checkin_status.sql", "0e4b4466a23d58eb9e7e370053ad7b52bc3285ea9461a8b99cac2bae88bba49d"},
		{"034_aggregation_capabilities.sql", "9a280f0afde18d33a6a278fe2577668c315abd88591d6aa1eebdfd3cf18ab74d"},
		{"035_aggregation_document.sql", "50fde5d314590553cf82caf1b593d807c92a569eaec54bd552caabdbc9be3f39"},
		{"036_account_no_cooldown.sql", "a5264b3fb42bf194fbd9c86983658dec113f064b01b86cf3f9a53528ab81894e"},
		{"037_api_key_secret.sql", "485696401f5eacbeb0a556f1c6ec936ae215d1d1ea248d8790331c2a97565b8f"},
		{"038_account_cooldown_source.sql", "abf2195241b1319514edab6c7c009104dec75978bde17e322e5f530160e3cf77"},
		{"039_drop_account_model_aliases.sql", "f71883ff60e5913ee32f71d7fadb425b07ebcd41195296d488d2ced9a8b44e71"},
		{"040_account_available_window.sql", "873d9f5bd64fc99b430a4cb5de4ea635eed3a049b535bb5f3ba0a414dde15d05"},
		{"041_account_available_schedule.sql", "707a9e41adc4526d9296b26772aae50104afe5b449fca03b27710d059e92ff30"},
		{"042_request_logs_created_id.sql", "b7675a7820d3e845cda11338272d977de502f2251c5987a0f951177b7f2a8bc3"},
		{"043_drop_unused_request_log_indexes.sql", "4a7a0e4164913055984bfca4bf94f8de682fcd70f71c87597433b299419701e1"},
		{"044_request_log_gateway_timing.sql", "95c6ecc91a5415d0d79cc08eab6d7630e841156233708282e4fe0e5a64f6f7e1"},
		{"045_request_attempt_details.sql", "4cc7b8dca5318a513272d2ad20c763919903f4cd6e0f274b8acea88867444617"},
		{"046_secret_migration_state.sql", "6469afa1302110de71a443de2103351b3a2fb9f6655dc068c755b219ceeda688"},
		{"047_credential_payload_composite_key.sql", "90fe800990e62a541b3a73c07217ae4981eb6cd7f433211f14c1e5fa84d3a521"},
		{"048_request_lifecycle_response_state.sql", "f9b1c71c83b282475a8b2581e9f69c507d51a15519c415ea08917f677e0514d3"},
		{"049_secret_migration_backup.sql", "0dd4c14704e12a422fa916e83912627881ed25fe0787f69cec195368fb7909a2"},
		{"050_quota_facts.sql", "e9de61180ceae7f5da5258d9cd75758cee1dbe422360eeb3e91ee9c0ac0a9c95"},
		{"051_usage_provenance_checkin_contract.sql", "de0c2d3d91d9040a4980523da89e7efd0aca445a8802d2d8bba91571dd72cafc"},
		{"052_stream_output_diagnostics.sql", "32574ef382407336b5e515086a6f6f68dc4029d3328bf780df2f898a3bbc2cfa"},
	}
	if len(sqliteMigrations) != len(want) {
		t.Fatalf("migration count = %d, want %d", len(sqliteMigrations), len(want))
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for i, item := range sqliteMigrations {
		if item.filename != want[i].filename {
			t.Fatalf("order[%d]=%s want %s", i, item.filename, want[i].filename)
		}
		got := migrationChecksum(item.sql)
		if got != want[i].checksum {
			t.Fatalf("%s checksum=%s want %s", item.filename, got, want[i].checksum)
		}
		digest := sha256.Sum256([]byte(item.sql))
		if hex.EncodeToString(digest[:]) != got {
			t.Fatalf("%s digest helper drifted", item.filename)
		}
		var recorded string
		if err := store.DB().QueryRow("SELECT checksum FROM schema_migrations WHERE filename = ?", item.filename).Scan(&recorded); err != nil {
			t.Fatal(err)
		}
		if recorded != want[i].checksum {
			t.Fatalf("recorded %s=%s want %s", item.filename, recorded, want[i].checksum)
		}
	}
}

func TestStoreBackupPrunesOlderSnapshots(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := OpenStore(filepath.Join(root, "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	dir := filepath.Join(root, "backups")
	if _, err := store.Backup(ctx, dir, 2); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if _, err := store.Backup(ctx, dir, 2); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if _, err := store.Backup(ctx, dir, 2); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var backups int
	for _, entry := range entries {
		if !entry.IsDir() && filepath.Ext(entry.Name()) == ".db" {
			backups++
		}
	}
	if backups != 2 {
		t.Fatalf("kept %d backups, want 2 (%v)", backups, entries)
	}
}

func TestPruneSQLiteBackupsRemovesDeployCutoverResidue(t *testing.T) {
	dir := t.TempDir()
	keepName := "qoder-20261220T010203.000000000Z.db"
	dropName := "qoder.db.pre-v0821-20261220-132613"
	for _, name := range []string{keepName, keepName + "-wal", keepName + "-shm", dropName, "qoder.db.pre-old.db-wal", "operator-notes.txt", "operator.db-wal", "operator.db-shm"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := pruneSQLiteBackups(dir, 3); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, entry := range entries {
		got[entry.Name()] = true
	}
	if !got[keepName] {
		t.Fatalf("missing official backup %s (%v)", keepName, got)
	}
	if !got["operator-notes.txt"] || !got["operator.db-wal"] || !got["operator.db-shm"] {
		t.Fatalf("pruned unrelated operator file (%v)", got)
	}
	if got[dropName] || got["qoder.db.pre-old.db-wal"] || got[keepName+"-wal"] || got[keepName+"-shm"] {
		t.Fatalf("deploy residue still present (%v)", got)
	}
}

func TestStreamOutputDiagnosticsMigrationPreservesExistingRows(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "stream-diagnostics.db")
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, schemaMigrationsDDL); err != nil {
		t.Fatal(err)
	}
	previous := &Store{db: db, path: path}
	for _, migration := range sqliteMigrations {
		if migration.filename == "052_stream_output_diagnostics.sql" {
			break
		}
		if err := previous.applyMigration(ctx, migration); err != nil {
			t.Fatalf("apply %s: %v", migration.filename, err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO request_logs (id, created_at, status) VALUES ('old', '2026-01-01T00:00:00Z', 'ok')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO request_stream_diagnostics (request_id, created_at, saw_done) VALUES ('old', '2026-01-01T00:00:00Z', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	entry, err := s.GetRequestLog(ctx, "old")
	if err != nil {
		t.Fatal(err)
	}
	d := entry.StreamDiagnostic
	if d == nil || !d.SawDone || d.FinishReason != "" ||
		d.RequestedMaxOutputTokens != nil || d.CatalogMaxOutputTokens != nil || d.SentMaxOutputTokens != nil {
		t.Fatalf("legacy diagnostic after migration: %+v", d)
	}
}

func TestStoreRecordsImmutableMigrationChecksums(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	rows, err := store.DB().QueryContext(ctx, "SELECT filename, checksum FROM schema_migrations ORDER BY filename")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var filename, checksum string
		if err := rows.Scan(&filename, &checksum); err != nil {
			t.Fatal(err)
		}
		if filename == "" || len(checksum) != 64 {
			t.Fatalf("migration filename=%q checksum=%q", filename, checksum)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count < 2 {
		t.Fatalf("migration count = %d, want at least 2", count)
	}
}

func TestStoreRejectsChangedAppliedMigration(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "qoder.db")
	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec("UPDATE schema_migrations SET checksum = 'changed' WHERE filename = '001_initial_schema.sql'"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(dbPath); err == nil {
		t.Fatal("expected migration checksum mismatch")
	}
}

const (
	requestLogProviderMigration = "006_request_log_provider.sql"
	requestLogProviderChecksum  = "2deb3ef3aa94df34a8ffd0ac50a69b6cb710e7bf2e9041fc1c1f0bdfd7cb0d67"
	requestLogProviderV0219     = "9b96b8d63286519b20791d2a3688c0b71efba6204015250ae9864c5cbcd1f0b4"
)

func TestRequestLogProviderMigrationKeepsV0218Bytes(t *testing.T) {
	var migration sqliteMigration
	for _, item := range sqliteMigrations {
		if item.filename == requestLogProviderMigration {
			migration = item
			break
		}
	}
	if migration.filename == "" {
		t.Fatal("missing 006_request_log_provider.sql")
	}
	got := migrationChecksum(migration.sql)
	if got != requestLogProviderChecksum {
		t.Fatalf("006 checksum = %s, want v0.2.18 %s", got, requestLogProviderChecksum)
	}
	if !checksumAccepted(migration, requestLogProviderV0219) {
		t.Fatal("expected v0.2.19 tab-indented checksum to remain accepted")
	}
}

func TestStoreOpensDatabaseWithV0219RequestLogProviderChecksum(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "qoder.db")
	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var recorded string
	if err := store.DB().QueryRow("SELECT checksum FROM schema_migrations WHERE filename = ?", requestLogProviderMigration).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != requestLogProviderChecksum {
		t.Fatalf("fresh 006 checksum = %s, want %s", recorded, requestLogProviderChecksum)
	}
	if _, err := store.DB().Exec("UPDATE schema_migrations SET checksum = ? WHERE filename = ?", requestLogProviderV0219, requestLogProviderMigration); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Close()
}

const (
	providerModelSettingsMigration = "007_provider_model_settings.sql"
	providerModelSettingsChecksum  = "b48b62c578bff658ee5843776fe16dd35d11d86c84800398c98d666eb777968a"
	providerModelSettingsRetabbed  = "8940e0c639008f811dd844add98865f700f32ca0a4fd672c1bcc0adf3f69ef71"
)

func TestProviderModelSettingsMigrationKeepsV0220Bytes(t *testing.T) {
	var migration sqliteMigration
	for _, item := range sqliteMigrations {
		if item.filename == providerModelSettingsMigration {
			migration = item
			break
		}
	}
	if migration.filename == "" {
		t.Fatal("missing 007_provider_model_settings.sql")
	}
	got := migrationChecksum(migration.sql)
	if got != providerModelSettingsChecksum {
		t.Fatalf("007 checksum = %s, want v0.2.20 %s", got, providerModelSettingsChecksum)
	}
	if !checksumAccepted(migration, providerModelSettingsRetabbed) {
		t.Fatal("expected retabbed 007 checksum to remain accepted")
	}
}

func TestStoreOpensDatabaseWithRetabbedProviderModelSettingsChecksum(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "qoder.db")
	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var recorded string
	if err := store.DB().QueryRow("SELECT checksum FROM schema_migrations WHERE filename = ?", providerModelSettingsMigration).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != providerModelSettingsChecksum {
		t.Fatalf("fresh 007 checksum = %s, want %s", recorded, providerModelSettingsChecksum)
	}
	if _, err := store.DB().Exec("UPDATE schema_migrations SET checksum = ? WHERE filename = ?", providerModelSettingsRetabbed, providerModelSettingsMigration); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Close()
}

func TestOpenStoreFailsClosedOnCorruptExistingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corrupt.db")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 128 {
		t.Fatalf("sqlite file too small: %d", len(raw))
	}
	for i := 100; i < 140; i++ {
		raw[i] = 0xAB
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(path); err == nil || !strings.Contains(err.Error(), "quick_check") {
		t.Fatalf("corrupt database open error = %v, want quick_check failure", err)
	}
}

func seedDatabaseBeforeQuotaFactsMigration(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &Store{db: db, path: path}
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, schemaMigrationsDDL); err != nil {
		t.Fatal(err)
	}
	for _, migration := range sqliteMigrations {
		if migration.filename == quotaFactsMigrationFilename {
			break
		}
		if err := store.applyMigration(ctx, migration); err != nil {
			t.Fatalf("apply %s: %v", migration.filename, err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO accounts (id, name, created_at, updated_at) VALUES ('acc', 'primary', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaMigrationCreatesVerifiedEncryptedBackupWithKeyring(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "qoder.db")
	backupDir := filepath.Join(root, "backups")
	seedDatabaseBeforeQuotaFactsMigration(t, path)
	ring := testKeyring(t, "master-1", testMasterKey(1), nil)
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	store := &Store{db: db, path: path, secrets: ring, schemaBackupDir: backupDir}
	if err := store.runMigrationsWithBackup(ctx); err != nil {
		t.Fatalf("runMigrationsWithBackup: %v", err)
	}
	defer store.Close()
	evidence := store.lastSchemaBackup
	if evidence.Path == "" || !evidence.Encrypted || evidence.QuickCheck != "ok" ||
		len(evidence.SHA256) != 64 || evidence.SHA256 == "" || evidence.Size <= 0 {
		t.Fatalf("schema migration backup evidence = %+v", evidence)
	}
	if !strings.HasSuffix(evidence.Name, sqliteEncryptedBackupSuffix) {
		t.Fatalf("backup name = %q, want encrypted suffix", evidence.Name)
	}
	raw, err := os.ReadFile(evidence.Path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("SQLite format 3")) || bytes.Contains(raw, []byte("primary")) {
		t.Fatal("encrypted schema migration backup retained plaintext SQLite bytes")
	}
	verified, err := verifyEncryptedSchemaMigrationBackup(ctx, evidence.Path, ring, schemaMigrationBackupPurpose(path))
	if err != nil || verified.SHA256 != evidence.SHA256 || verified.QuickCheck != "ok" {
		t.Fatalf("verify encrypted backup = %+v err=%v", verified, err)
	}
	if _, err := store.LatestQuotaFact(ctx, "acc"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("quota_facts table missing: %v", err)
	}
	wrongRing := testKeyring(t, "master-1", testMasterKey(2), nil)
	if _, err := verifyEncryptedSchemaMigrationBackup(ctx, evidence.Path, wrongRing, schemaMigrationBackupPurpose(path)); err == nil {
		t.Fatal("wrong master key decrypted encrypted schema migration backup")
	}
}

func TestSchemaMigrationBackupFailsClosedWhenDirectoryUnwritable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qoder.db")
	seedDatabaseBeforeQuotaFactsMigration(t, path)
	backupDir := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(backupDir, []byte("not-a-directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	store := &Store{db: db, path: path, schemaBackupDir: backupDir}
	if err := store.runMigrationsWithBackup(context.Background()); err == nil {
		t.Fatal("pending migration succeeded without verified backup")
	}
	var applied int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE filename = ?`, quotaFactsMigrationFilename).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied != 0 {
		t.Fatal("pending migration was recorded despite backup failure")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}
