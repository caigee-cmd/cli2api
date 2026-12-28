package store

import (
	"context"
	"database/sql"
	"fmt"
)

// 048 is appended through init instead of editing the published migration
// slice. The canonical SQL below is checksummed exactly like every earlier
// migration; applyRequestLifecycleMigration executes the same DDL with
// per-column guards so a pre-release database that already has part of the
// lifecycle schema can converge without a manual rebuild.
const requestLifecycleMigrationFilename = "048_request_lifecycle_response_state.sql"

const requestLifecycleMigrationSQL = `
ALTER TABLE request_logs ADD COLUMN lifecycle_state TEXT NOT NULL DEFAULT '';
ALTER TABLE request_logs ADD COLUMN lifecycle_version INTEGER NOT NULL DEFAULT 0;
ALTER TABLE request_logs ADD COLUMN attempting_at TEXT;
ALTER TABLE request_logs ADD COLUMN streaming_at TEXT;
ALTER TABLE request_logs ADD COLUMN last_transition_at TEXT NOT NULL DEFAULT '';
UPDATE request_logs SET
  lifecycle_state = CASE
    WHEN status IN ('ok', 'error', 'incomplete', 'canceled', 'terminal') THEN 'terminal'
    WHEN status = 'streaming' THEN 'streaming'
    WHEN status = 'attempting' THEN 'attempting'
    ELSE 'started'
  END,
  lifecycle_version = CASE WHEN lifecycle_version = 0 THEN 1 ELSE lifecycle_version END,
  attempting_at = CASE WHEN attempting_at IS NULL AND status IN ('attempting', 'streaming', 'ok', 'error', 'incomplete', 'canceled', 'terminal') THEN created_at ELSE attempting_at END,
  streaming_at = CASE WHEN streaming_at IS NULL AND status IN ('streaming', 'ok', 'error', 'incomplete', 'canceled', 'terminal') THEN created_at ELSE streaming_at END,
  last_transition_at = CASE WHEN last_transition_at = '' THEN COALESCE(finished_at, created_at) ELSE last_transition_at END
WHERE lifecycle_state = '' OR lifecycle_version = 0 OR last_transition_at = '';
CREATE INDEX IF NOT EXISTS request_logs_lifecycle_state ON request_logs(lifecycle_state, created_at DESC);
CREATE INDEX IF NOT EXISTS request_logs_open_lifecycle ON request_logs(status, created_at) WHERE finished_at IS NULL;
CREATE TABLE IF NOT EXISTS response_states (
  api_key_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  response_id TEXT NOT NULL,
  ciphertext BLOB NOT NULL,
  size_bytes INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  PRIMARY KEY (api_key_id, session_id, response_id)
);
CREATE INDEX IF NOT EXISTS response_states_expires_at ON response_states(expires_at);
CREATE INDEX IF NOT EXISTS response_states_scope_updated ON response_states(api_key_id, session_id, updated_at DESC);
CREATE TABLE IF NOT EXISTS state_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  scope TEXT NOT NULL,
  entity_id TEXT NOT NULL,
  account_id TEXT NOT NULL DEFAULT '',
  state_version INTEGER NOT NULL,
  observed_at TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT '',
  epoch INTEGER NOT NULL DEFAULT 0,
  event_type TEXT NOT NULL DEFAULT '',
  payload BLOB,
  created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS state_events_entity_version ON state_events(scope, entity_id, state_version);
CREATE INDEX IF NOT EXISTS state_events_account_version ON state_events(account_id, state_version DESC);
CREATE INDEX IF NOT EXISTS state_events_observed_at ON state_events(observed_at);
CREATE INDEX IF NOT EXISTS checkin_records_created_at ON checkin_records(created_at);`

func applyRequestLifecycleMigration(ctx context.Context, tx *sql.Tx) error {
	if err := ensureRequestLogLifecycleColumns(ctx, tx); err != nil {
		return err
	}
	statements := []string{
		`UPDATE request_logs SET
  lifecycle_state = CASE
    WHEN status IN ('ok', 'error', 'incomplete', 'canceled', 'terminal') THEN 'terminal'
    WHEN status = 'streaming' THEN 'streaming'
    WHEN status = 'attempting' THEN 'attempting'
    ELSE 'started'
  END,
  lifecycle_version = CASE WHEN lifecycle_version = 0 THEN 1 ELSE lifecycle_version END,
  attempting_at = CASE WHEN attempting_at IS NULL AND status IN ('attempting', 'streaming', 'ok', 'error', 'incomplete', 'canceled', 'terminal') THEN created_at ELSE attempting_at END,
  streaming_at = CASE WHEN streaming_at IS NULL AND status IN ('streaming', 'ok', 'error', 'incomplete', 'canceled', 'terminal') THEN created_at ELSE streaming_at END,
  last_transition_at = CASE WHEN last_transition_at = '' THEN COALESCE(finished_at, created_at) ELSE last_transition_at END
WHERE lifecycle_state = '' OR lifecycle_version = 0 OR last_transition_at = ''`,
		`CREATE INDEX IF NOT EXISTS request_logs_lifecycle_state ON request_logs(lifecycle_state, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS request_logs_open_lifecycle ON request_logs(status, created_at) WHERE finished_at IS NULL`,
		`CREATE TABLE IF NOT EXISTS response_states (
  api_key_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  response_id TEXT NOT NULL,
  ciphertext BLOB NOT NULL,
  size_bytes INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  PRIMARY KEY (api_key_id, session_id, response_id)
)`,
		`CREATE INDEX IF NOT EXISTS response_states_expires_at ON response_states(expires_at)`,
		`CREATE INDEX IF NOT EXISTS response_states_scope_updated ON response_states(api_key_id, session_id, updated_at DESC)`,
		`CREATE TABLE IF NOT EXISTS state_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  scope TEXT NOT NULL,
  entity_id TEXT NOT NULL,
  account_id TEXT NOT NULL DEFAULT '',
  state_version INTEGER NOT NULL,
  observed_at TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT '',
  epoch INTEGER NOT NULL DEFAULT 0,
  event_type TEXT NOT NULL DEFAULT '',
  payload BLOB,
  created_at TEXT NOT NULL
)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS state_events_entity_version ON state_events(scope, entity_id, state_version)`,
		`CREATE INDEX IF NOT EXISTS state_events_account_version ON state_events(account_id, state_version DESC)`,
		`CREATE INDEX IF NOT EXISTS state_events_observed_at ON state_events(observed_at)`,
		`CREATE INDEX IF NOT EXISTS checkin_records_created_at ON checkin_records(created_at)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("apply request lifecycle migration: %w", err)
		}
	}
	return nil
}

func ensureRequestLogLifecycleColumns(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(request_logs)`)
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
		{name: "lifecycle_state", definition: "lifecycle_state TEXT NOT NULL DEFAULT ''"},
		{name: "lifecycle_version", definition: "lifecycle_version INTEGER NOT NULL DEFAULT 0"},
		{name: "attempting_at", definition: "attempting_at TEXT"},
		{name: "streaming_at", definition: "streaming_at TEXT"},
		{name: "last_transition_at", definition: "last_transition_at TEXT NOT NULL DEFAULT ''"},
	}
	for _, column := range columns {
		if existing[column.name] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE request_logs ADD COLUMN `+column.definition); err != nil {
			return err
		}
	}
	return nil
}
