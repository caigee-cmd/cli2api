package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"time"
)

type sqliteMigration struct {
	filename        string
	sql             string
	legacyChecksums []string
	// apply overrides sql execution for migrations that must tolerate schema
	// drift from pre-release builds. sql remains the canonical checksum input.
	apply func(context.Context, *sql.Tx) error
}

var sqliteMigrations = []sqliteMigration{
	{filename: "001_initial_schema.sql", sql: `
CREATE TABLE IF NOT EXISTS accounts (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  remote_uid TEXT NOT NULL DEFAULT '',
  auth_type TEXT NOT NULL DEFAULT 'none',
  enabled INTEGER NOT NULL DEFAULT 1,
  max_inflight INTEGER NOT NULL DEFAULT 4,
  priority INTEGER NOT NULL DEFAULT 50,
  status TEXT NOT NULL DEFAULT 'offline',
  last_error TEXT NOT NULL DEFAULT '',
  last_error_kind TEXT NOT NULL DEFAULT '',
  cooldown_until TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS account_credentials (
  account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
  user_blob BLOB NOT NULL,
  machine_id TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS model_settings (
  model_id TEXT PRIMARY KEY,
  context_length INTEGER NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS app_secrets (
  name TEXT PRIMARY KEY,
  value TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);`},
	{filename: "002_normalize_model_settings.sql", sql: `
INSERT INTO model_settings (model_id, context_length, updated_at)
SELECT CASE model_id
  WHEN 'qmodel' THEN 'qwen3.7-plus'
  WHEN 'dmodel' THEN 'deepseek-v4-pro'
  WHEN 'dfmodel' THEN 'deepseek-v4-flash'
  WHEN 'kmodel' THEN 'kimi-k2.7-code'
  WHEN 'mmodel' THEN 'minimax-m3'
  WHEN 'gm51model' THEN 'glm-5.1'
END, context_length, updated_at
FROM model_settings
WHERE model_id IN ('qmodel', 'dmodel', 'dfmodel', 'kmodel', 'mmodel', 'gm51model')
ON CONFLICT(model_id) DO NOTHING;
INSERT INTO model_settings (model_id, context_length, updated_at)
SELECT 'glm-5.2', context_length, updated_at
FROM model_settings
WHERE model_id = 'qmodel'
ON CONFLICT(model_id) DO NOTHING;
DELETE FROM model_settings
WHERE model_id IN ('qmodel', 'dmodel', 'dfmodel', 'kmodel', 'mmodel', 'gm51model');`},
	{filename: "003_account_providers.sql", sql: `
ALTER TABLE accounts ADD COLUMN provider TEXT NOT NULL DEFAULT 'qoder';
ALTER TABLE accounts ADD COLUMN provider_region TEXT NOT NULL DEFAULT 'global';
CREATE TABLE IF NOT EXISTS account_credential_payloads (
  account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
  format TEXT NOT NULL,
  payload BLOB NOT NULL,
  updated_at TEXT NOT NULL
);`},
	{filename: "004_request_logs.sql", sql: `
CREATE TABLE IF NOT EXISTS request_logs (
  id TEXT PRIMARY KEY,
  created_at TEXT NOT NULL,
  finished_at TEXT,
  stream INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL,
  requested_model TEXT NOT NULL DEFAULT '',
  mapped_model TEXT NOT NULL DEFAULT '',
  account_id TEXT,
  prompt_tokens INTEGER,
  completion_tokens INTEGER,
  cache_read_tokens INTEGER,
  cache_write_tokens INTEGER,
  usage_source TEXT NOT NULL DEFAULT '',
  credits REAL,
  latency_ms INTEGER,
  ttfb_ms INTEGER,
  error_kind TEXT NOT NULL DEFAULT '',
  error_code TEXT NOT NULL DEFAULT '',
  error_message TEXT NOT NULL DEFAULT '',
  attempt_count INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS request_logs_created_at ON request_logs(created_at DESC);
CREATE INDEX IF NOT EXISTS request_logs_account_id ON request_logs(account_id);
CREATE INDEX IF NOT EXISTS request_logs_status ON request_logs(status);
CREATE TABLE IF NOT EXISTS request_attempts (
  id TEXT PRIMARY KEY,
  request_id TEXT NOT NULL REFERENCES request_logs(id) ON DELETE CASCADE,
  attempt_index INTEGER NOT NULL,
  account_id TEXT NOT NULL DEFAULT '',
  started_at TEXT NOT NULL,
  finished_at TEXT,
  status TEXT NOT NULL,
  http_status INTEGER,
  error_kind TEXT NOT NULL DEFAULT '',
  error_message TEXT NOT NULL DEFAULT '',
  latency_ms INTEGER,
  prompt_tokens INTEGER,
  completion_tokens INTEGER,
  usage_source TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS request_attempts_request_id ON request_attempts(request_id);`},
	{filename: "005_account_drop_system_prompt.sql", sql: `
ALTER TABLE accounts ADD COLUMN drop_system_prompt INTEGER NOT NULL DEFAULT 1;`},
	{filename: "006_request_log_provider.sql", sql: `
ALTER TABLE request_logs ADD COLUMN provider TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS request_logs_provider ON request_logs(provider);`,
		// v0.2.19 retabbed this SQL; keep that checksum bootable.
		legacyChecksums: []string{"9b96b8d63286519b20791d2a3688c0b71efba6204015250ae9864c5cbcd1f0b4"}},
	{filename: "007_provider_model_settings.sql", sql: `
	CREATE TABLE IF NOT EXISTS provider_model_settings (
	  provider TEXT NOT NULL,
	  model_id TEXT NOT NULL,
	  max_mode INTEGER NOT NULL DEFAULT 0,
	  updated_at TEXT NOT NULL,
	  PRIMARY KEY (provider, model_id)
	);`,
		// Named-key work retabbed this SQL on main before a release.
		legacyChecksums: []string{"8940e0c639008f811dd844add98865f700f32ca0a4fd672c1bcc0adf3f69ef71"}},
	{filename: "008_api_keys.sql", sql: `
CREATE TABLE IF NOT EXISTS api_keys (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  prefix TEXT NOT NULL,
  providers_json TEXT NOT NULL DEFAULT '[]',
  enabled INTEGER NOT NULL DEFAULT 1,
  last_used_at TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS api_keys_hash ON api_keys(key_hash);
CREATE INDEX IF NOT EXISTS api_keys_created_at ON api_keys(created_at DESC);`},
	{filename: "009_provider_model_reasoning.sql", sql: `
ALTER TABLE provider_model_settings ADD COLUMN reasoning_effort TEXT NOT NULL DEFAULT '';`},
	{filename: "010_workbuddy_auto_checkin.sql", sql: `
ALTER TABLE accounts ADD COLUMN workbuddy_auto_checkin INTEGER NOT NULL DEFAULT 0;
ALTER TABLE accounts ADD COLUMN last_checkin_at TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN last_checkin_msg TEXT NOT NULL DEFAULT '';`},
	{filename: "011_account_cooldowns.sql", sql: `
CREATE TABLE IF NOT EXISTS account_cooldowns (
  account_id TEXT NOT NULL,
  model TEXT NOT NULL DEFAULT '',
  down_until TEXT NOT NULL,
  backoff_level INTEGER NOT NULL DEFAULT 0,
  kind TEXT NOT NULL DEFAULT '',
  message TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (account_id, model)
);
CREATE INDEX IF NOT EXISTS account_cooldowns_until ON account_cooldowns(down_until);`},
	{filename: "012_account_cooldown_model_kind.sql", sql: `
ALTER TABLE account_cooldowns ADD COLUMN model_kind TEXT NOT NULL DEFAULT '';`},
	{filename: "013_checkin_records.sql", sql: `
ALTER TABLE accounts ADD COLUMN last_checkin_status TEXT NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS checkin_records (
  id TEXT PRIMARY KEY,
  account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  status TEXT NOT NULL,
  message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS checkin_records_account_created_at ON checkin_records(account_id, created_at DESC);`},
	{filename: "014_request_log_routing.sql", sql: `
ALTER TABLE request_logs ADD COLUMN routing TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS request_logs_routing ON request_logs(routing);`},
	{filename: "015_account_quota_state.sql", sql: `
ALTER TABLE accounts ADD COLUMN quota_json TEXT NOT NULL DEFAULT '';`},
	{filename: "016_request_stream_diagnostics.sql", sql: `
CREATE TABLE IF NOT EXISTS request_stream_diagnostics (
  request_id TEXT PRIMARY KEY REFERENCES request_logs(id) ON DELETE CASCADE,
  created_at TEXT NOT NULL,
  finished_at TEXT,
  upstream_status INTEGER,
  upstream_request_id TEXT NOT NULL DEFAULT '',
  context_err TEXT NOT NULL DEFAULT '',
  cancellation_source TEXT NOT NULL DEFAULT '',
  relay_error TEXT NOT NULL DEFAULT '',
  sse_event_count INTEGER NOT NULL DEFAULT 0,
  bytes_read INTEGER NOT NULL DEFAULT 0,
  content_length INTEGER NOT NULL DEFAULT 0,
  last_event TEXT NOT NULL DEFAULT '',
  saw_done INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS request_stream_diagnostics_created_at ON request_stream_diagnostics(created_at DESC);`},
	{filename: "017_request_message_shape.sql", sql: `
ALTER TABLE request_logs ADD COLUMN message_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE request_logs ADD COLUMN empty_message_indexes TEXT NOT NULL DEFAULT '';
ALTER TABLE request_logs ADD COLUMN message_roles TEXT NOT NULL DEFAULT '';`},
	{filename: "018_workbuddy_checkin_time.sql", sql: `
ALTER TABLE accounts ADD COLUMN workbuddy_checkin_time TEXT NOT NULL DEFAULT '09:00';`},
	{filename: "019_account_proxy.sql", sql: `
ALTER TABLE accounts ADD COLUMN proxy_url TEXT NOT NULL DEFAULT '';`},
	{filename: "020_request_usage_details.sql", sql: `
CREATE TABLE IF NOT EXISTS request_usage_details (
  request_id TEXT PRIMARY KEY REFERENCES request_logs(id) ON DELETE CASCADE,
  created_at TEXT NOT NULL,
  provider TEXT NOT NULL DEFAULT '',
  credit REAL,
  unit TEXT NOT NULL DEFAULT 'credits'
);
CREATE INDEX IF NOT EXISTS request_usage_details_created_at ON request_usage_details(created_at DESC);
INSERT OR IGNORE INTO request_usage_details (request_id, created_at, provider, credit, unit)
  SELECT rl.id, rl.created_at, COALESCE(NULLIF(rl.provider, ''), a.provider, ''), rl.credits, 'credits'
  FROM request_logs rl
  LEFT JOIN accounts a ON a.id = rl.account_id
  WHERE rl.credits IS NOT NULL;`},
	{filename: "021_provider_checkin.sql", sql: `
ALTER TABLE accounts ADD COLUMN auto_checkin INTEGER NOT NULL DEFAULT 0;
ALTER TABLE accounts ADD COLUMN checkin_time TEXT NOT NULL DEFAULT '';
UPDATE accounts SET auto_checkin = workbuddy_auto_checkin, checkin_time = workbuddy_checkin_time
  WHERE provider = 'workbuddy';`},
	{filename: "022_request_log_reasoning.sql", sql: `
ALTER TABLE request_logs ADD COLUMN requested_reasoning TEXT NOT NULL DEFAULT '';
ALTER TABLE request_logs ADD COLUMN resolved_reasoning TEXT NOT NULL DEFAULT '';`},
	{filename: "023_account_model_routing.sql", sql: `
CREATE TABLE IF NOT EXISTS account_model_aliases (
  account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  alias TEXT NOT NULL,
  model_id TEXT NOT NULL,
  PRIMARY KEY (account_id, alias)
);
CREATE TABLE IF NOT EXISTS account_enabled_models (
  account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  model_id TEXT NOT NULL,
  PRIMARY KEY (account_id, model_id)
	);`},
	{filename: "024_trae_keep_system_prompt.sql", sql: `
UPDATE accounts SET drop_system_prompt = 0 WHERE provider = 'trae';`},
	{filename: "025_request_log_api_key.sql", sql: `
ALTER TABLE request_logs ADD COLUMN api_key_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS request_logs_api_key_id ON request_logs(api_key_id);`},
	{filename: "026_request_log_detail_expiry.sql", sql: `
ALTER TABLE request_logs ADD COLUMN detail_expired INTEGER NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS request_logs_detail_expired ON request_logs(detail_expired, created_at);`},
	{filename: "027_api_key_max_inflight.sql", sql: `
ALTER TABLE api_keys ADD COLUMN max_inflight INTEGER NOT NULL DEFAULT 0;`},
	{filename: "028_account_credit_floor.sql", sql: `
ALTER TABLE accounts ADD COLUMN credit_floor REAL;`},
	{filename: "029_account_percent_floor.sql", sql: `
ALTER TABLE accounts ADD COLUMN percent_floor REAL;`},
	{filename: "030_api_key_model_aggregation.sql", sql: `
ALTER TABLE api_keys ADD COLUMN model_aggregation INTEGER NOT NULL DEFAULT 0;`},
	{filename: "031_aggregations.sql", sql: `
CREATE TABLE IF NOT EXISTS aggregation_models (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  strategy TEXT NOT NULL DEFAULT 'priority',
  allow_fallbacks INTEGER NOT NULL DEFAULT 1,
  max_attempts INTEGER NOT NULL DEFAULT 3,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS aggregation_members (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  agg_id TEXT NOT NULL REFERENCES aggregation_models(id) ON DELETE CASCADE,
  provider TEXT NOT NULL,
  region TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL,
  priority INTEGER NOT NULL DEFAULT 0,
  weight INTEGER NOT NULL DEFAULT 100
);
CREATE INDEX IF NOT EXISTS aggregation_members_agg ON aggregation_members(agg_id);`},
	{filename: "032_aggregation_member_account.sql", sql: `
ALTER TABLE aggregation_members ADD COLUMN account_id TEXT NOT NULL DEFAULT '';`},
	{filename: "033_account_checkin_status.sql", sql: `
ALTER TABLE accounts ADD COLUMN last_checkin_source TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN last_checkin_synced_at TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN checkin_auto_time TEXT NOT NULL DEFAULT '';`},
	{filename: "034_aggregation_capabilities.sql", sql: `
ALTER TABLE aggregation_models ADD COLUMN context_length INTEGER NOT NULL DEFAULT 0;
ALTER TABLE aggregation_models ADD COLUMN max_output_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE aggregation_models ADD COLUMN reasoning_options TEXT NOT NULL DEFAULT '';
ALTER TABLE aggregation_models ADD COLUMN reasoning_effort TEXT NOT NULL DEFAULT '';`},
	{filename: "035_aggregation_document.sql", sql: `
ALTER TABLE aggregation_models ADD COLUMN document TEXT NOT NULL DEFAULT '';`},
	{filename: "036_account_no_cooldown.sql", sql: `
ALTER TABLE accounts ADD COLUMN no_cooldown INTEGER NOT NULL DEFAULT 0;`},
	{filename: "037_api_key_secret.sql", sql: `
ALTER TABLE api_keys ADD COLUMN secret_ciphertext TEXT NOT NULL DEFAULT '';`},
	{filename: "038_account_cooldown_source.sql", sql: `
CREATE TABLE account_cooldowns_v2 (
  account_id TEXT NOT NULL,
  model TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT 'upstream',
  down_until TEXT NOT NULL,
  backoff_level INTEGER NOT NULL DEFAULT 0,
  kind TEXT NOT NULL DEFAULT '',
  message TEXT NOT NULL DEFAULT '',
  model_kind TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (account_id, model, source)
);
INSERT INTO account_cooldowns_v2 (account_id, model, source, down_until, backoff_level, kind, message, model_kind, updated_at)
SELECT account_id, model, 'upstream', down_until, backoff_level, kind, message, model_kind, updated_at
FROM account_cooldowns;
DROP TABLE account_cooldowns;
ALTER TABLE account_cooldowns_v2 RENAME TO account_cooldowns;
CREATE INDEX IF NOT EXISTS account_cooldowns_until ON account_cooldowns(down_until);`},
	{filename: "039_drop_account_model_aliases.sql", sql: `
DROP TABLE IF EXISTS account_model_aliases;`},
	{filename: "040_account_available_window.sql", sql: `
ALTER TABLE accounts ADD COLUMN available_start TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN available_end TEXT NOT NULL DEFAULT '';`},
	{filename: "041_account_available_schedule.sql", sql: `
ALTER TABLE accounts ADD COLUMN available_timezone TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN available_days TEXT NOT NULL DEFAULT '';`},
	{filename: "042_request_logs_created_id.sql", sql: `
CREATE INDEX IF NOT EXISTS request_logs_created_at_id ON request_logs(created_at DESC, id DESC);`},
	{filename: "043_drop_unused_request_log_indexes.sql", sql: `
DROP INDEX IF EXISTS request_logs_created_at;
DROP INDEX IF EXISTS request_logs_provider;
DROP INDEX IF EXISTS request_logs_routing;`},
	{filename: "044_request_log_gateway_timing.sql", sql: `
ALTER TABLE request_logs ADD COLUMN parse_ms INTEGER;
ALTER TABLE request_logs ADD COLUMN upstream_start_ms INTEGER;`},
	{filename: "045_request_attempt_details.sql", sql: `
ALTER TABLE request_attempts ADD COLUMN error_code TEXT NOT NULL DEFAULT '';
ALTER TABLE request_attempts ADD COLUMN route_model TEXT NOT NULL DEFAULT '';`,
		apply: ensureRequestAttemptDetailColumns},
	{filename: "046_secret_migration_state.sql", sql: `
CREATE TABLE IF NOT EXISTS secret_migration_state (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  master_key_id TEXT NOT NULL DEFAULT '',
  completed_at TEXT NOT NULL DEFAULT ''
);`},
	{filename: "047_credential_payload_composite_key.sql", sql: `
CREATE TABLE account_credential_payloads_v2 (
  account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  format TEXT NOT NULL,
  payload BLOB NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (account_id, format)
);
INSERT OR REPLACE INTO account_credential_payloads_v2 (account_id, format, payload, updated_at)
SELECT account_id, format, payload, updated_at
FROM account_credential_payloads;
DROP TABLE account_credential_payloads;
ALTER TABLE account_credential_payloads_v2 RENAME TO account_credential_payloads;`,
		apply: ensureCredentialPayloadCompositeKey},
	{filename: requestLifecycleMigrationFilename, sql: requestLifecycleMigrationSQL, apply: applyRequestLifecycleMigration},
	{filename: secretMigrationMetadataFilename, sql: secretMigrationMetadataSQL, apply: ensureSecretMigrationMetadataColumns},
	{filename: quotaFactsMigrationFilename, sql: quotaFactsMigrationSQL, apply: migrateQuotaFacts},
	{filename: usageProvenanceCheckinContractFilename, sql: usageProvenanceCheckinContractSQL, apply: applyUsageProvenanceCheckinContract},
	{filename: "052_stream_output_diagnostics.sql", sql: `
ALTER TABLE request_stream_diagnostics ADD COLUMN finish_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE request_stream_diagnostics ADD COLUMN requested_max_output_tokens INTEGER;
ALTER TABLE request_stream_diagnostics ADD COLUMN catalog_max_output_tokens INTEGER;
ALTER TABLE request_stream_diagnostics ADD COLUMN sent_max_output_tokens INTEGER;`},
}

const schemaMigrationsDDL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
  filename TEXT PRIMARY KEY,
  checksum TEXT NOT NULL,
  applied_at TEXT NOT NULL
);`

func (s *Store) runMigrations(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, schemaMigrationsDDL); err != nil {
		return fmt.Errorf("create schema migrations table: %w", err)
	}
	for _, migration := range sqliteMigrations {
		if err := s.applyMigration(ctx, migration); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) applyMigration(ctx context.Context, migration sqliteMigration) error {
	checksum := migrationChecksum(migration.sql)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration %s: %w", migration.filename, err)
	}
	defer tx.Rollback()

	var appliedChecksum string
	err = tx.QueryRowContext(ctx, "SELECT checksum FROM schema_migrations WHERE filename = ?", migration.filename).Scan(&appliedChecksum)
	switch {
	case err == nil:
		if !checksumAccepted(migration, appliedChecksum) {
			return fmt.Errorf("migration %s checksum mismatch", migration.filename)
		}
		return tx.Commit()
	case err != sql.ErrNoRows:
		return fmt.Errorf("read migration %s: %w", migration.filename, err)
	}

	if migration.apply != nil {
		if err := migration.apply(ctx, tx); err != nil {
			return fmt.Errorf("apply migration %s: %w", migration.filename, err)
		}
	} else if _, err := tx.ExecContext(ctx, migration.sql); err != nil {
		return fmt.Errorf("apply migration %s: %w", migration.filename, err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (filename, checksum, applied_at) VALUES (?, ?, ?)", migration.filename, checksum, formatTime(time.Now().UTC())); err != nil {
		return fmt.Errorf("record migration %s: %w", migration.filename, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration %s: %w", migration.filename, err)
	}
	return nil
}

// ensureRequestAttemptDetailColumns tolerates databases produced by pre-release
// builds that already contain these columns without a recorded migration. Each
// column is checked independently so a partially drifted schema converges.
func ensureRequestAttemptDetailColumns(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(request_attempts)`)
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
	columns := []struct {
		name       string
		definition string
	}{
		{name: "error_code", definition: "error_code TEXT NOT NULL DEFAULT ''"},
		{name: "route_model", definition: "route_model TEXT NOT NULL DEFAULT ''"},
	}
	for _, column := range columns {
		if existing[column.name] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE request_attempts ADD COLUMN `+column.definition); err != nil {
			return err
		}
	}
	return nil
}

// ensureCredentialPayloadCompositeKey tolerates a pre-release database that
// already has the composite (account_id, format) primary key without a
// recorded migration row. The canonical SQL stays unchanged for checksums.
func ensureCredentialPayloadCompositeKey(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(account_credential_payloads)`)
	if err != nil {
		return err
	}
	pk := make([]string, 0, 2)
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
		if primaryKey > 0 {
			pk = append(pk, name)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(pk) == 2 && pk[0] == "account_id" && pk[1] == "format" {
		return nil
	}
	statements := []string{
		`DROP TABLE IF EXISTS account_credential_payloads_v2`,
		`CREATE TABLE account_credential_payloads_v2 (
  account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  format TEXT NOT NULL,
  payload BLOB NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (account_id, format)
)`,
		`INSERT OR REPLACE INTO account_credential_payloads_v2 (account_id, format, payload, updated_at)
SELECT account_id, format, payload, updated_at
FROM account_credential_payloads`,
		`DROP TABLE account_credential_payloads`,
		`ALTER TABLE account_credential_payloads_v2 RENAME TO account_credential_payloads`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func checksumAccepted(migration sqliteMigration, appliedChecksum string) bool {
	if appliedChecksum == migrationChecksum(migration.sql) {
		return true
	}
	for _, legacy := range migration.legacyChecksums {
		if appliedChecksum != "" && appliedChecksum == legacy {
			return true
		}
	}
	return false
}

func migrationChecksum(sqlText string) string {
	sum := sha256.Sum256([]byte(sqlText))
	return hex.EncodeToString(sum[:])
}
