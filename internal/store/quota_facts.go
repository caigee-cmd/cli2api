package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// 050 is appended through init to avoid modifying the published migration
// slice. Its canonical SQL is checksummed exactly like every earlier
// migration; migrateQuotaFacts tolerates pre-release databases that already
// contain the quota_facts table without a recorded migration row.
const quotaFactsMigrationFilename = "050_quota_facts.sql"

const quotaFactsMigrationSQL = `
CREATE TABLE IF NOT EXISTS quota_facts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  state_version INTEGER NOT NULL DEFAULT 0,
  observed_at TEXT NOT NULL,
  unit TEXT NOT NULL DEFAULT '',
  remaining REAL,
  total REAL,
  windows BLOB,
  packages BLOB,
  reset_at TEXT NOT NULL DEFAULT '',
  fetched_at TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT '',
  confidence TEXT NOT NULL,
  raw_payload_hash TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS quota_facts_account_version ON quota_facts(account_id, state_version);
CREATE INDEX IF NOT EXISTS quota_facts_account_observed ON quota_facts(account_id, observed_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS quota_facts_observed_at ON quota_facts(observed_at);`

func init() {
	// Register 050 strictly after 049 and before 051 regardless of Go file order.
	pos := len(sqliteMigrations)
	for i, migration := range sqliteMigrations {
		if migration.filename == secretMigrationMetadataFilename {
			pos = i + 1
			break
		}
	}
	migration := sqliteMigration{
		filename: quotaFactsMigrationFilename,
		sql:      quotaFactsMigrationSQL,
		apply:    migrateQuotaFacts,
	}
	sqliteMigrations = append(sqliteMigrations, sqliteMigration{})
	copy(sqliteMigrations[pos+1:], sqliteMigrations[pos:])
	sqliteMigrations[pos] = migration
}
func migrateQuotaFacts(ctx context.Context, tx *sql.Tx) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS quota_facts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  state_version INTEGER NOT NULL DEFAULT 0,
  observed_at TEXT NOT NULL,
  unit TEXT NOT NULL DEFAULT '',
  remaining REAL,
  total REAL,
  windows BLOB,
  packages BLOB,
  reset_at TEXT NOT NULL DEFAULT '',
  fetched_at TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT '',
  confidence TEXT NOT NULL,
  raw_payload_hash TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS quota_facts_account_version ON quota_facts(account_id, state_version)`,
		`CREATE INDEX IF NOT EXISTS quota_facts_account_observed ON quota_facts(account_id, observed_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS quota_facts_observed_at ON quota_facts(observed_at)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("apply quota facts migration: %w", err)
		}
	}
	return nil
}

// QuotaFactRecord is one provider-neutral quota observation persisted in its
// own table, independent of the state-event JSON payload.
type QuotaFactRecord struct {
	ID           int64               `json:"id"`
	AccountID    string              `json:"account_id"`
	StateVersion uint64              `json:"state_version"`
	ObservedAt   time.Time           `json:"observed_at"`
	Fact         providers.QuotaFact `json:"fact"`
	CreatedAt    time.Time           `json:"created_at"`
}

// SaveQuotaFact persists one quota fact without ever representing "unknown" as
// a zero balance. An empty confidence is normalized to unknown, and the store
// keeps the existing monotonic confidence rule: confirmed facts cannot be
// overwritten by estimated or unknown facts, and unknown/estimated are never
// downgraded by older observations.
func (s *Store) SaveQuotaFact(ctx context.Context, accountID string, stateVersion uint64, observedAt time.Time, fact providers.QuotaFact) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("sqlite store unavailable")
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return false, fmt.Errorf("quota fact account id required")
	}
	fact.Confidence = fact.Confidence.Effective()
	if err := fact.Validate(); err != nil {
		return false, err
	}
	if observedAt.IsZero() {
		observedAt = time.Now().UTC()
	} else {
		observedAt = observedAt.UTC()
	}
	createdAt := time.Now().UTC()
	windows, err := json.Marshal(fact.Windows)
	if err != nil {
		return false, fmt.Errorf("marshal quota fact windows: %w", err)
	}
	packages, err := json.Marshal(fact.Packages)
	if err != nil {
		return false, fmt.Errorf("marshal quota fact packages: %w", err)
	}
	var remaining, total any
	if fact.Remaining != nil {
		remaining = *fact.Remaining
	}
	if fact.Total != nil {
		total = *fact.Total
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin quota fact save: %w", err)
	}
	defer tx.Rollback()

	var latestVersion, latestObserved string
	var latestConfidence string
	err = tx.QueryRowContext(ctx, `
SELECT state_version, observed_at, confidence FROM quota_facts
WHERE account_id = ?
ORDER BY state_version DESC, observed_at DESC, id DESC LIMIT 1`, accountID).
		Scan(&latestVersion, &latestObserved, &latestConfidence)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("read latest quota fact: %w", err)
	}
	if err == nil {
		var haveVersion uint64
		if _, err := fmt.Sscan(latestVersion, &haveVersion); err != nil {
			return false, fmt.Errorf("parse latest quota fact version: %w", err)
		}
		priorTime := parseTime(latestObserved)
		if stateVersion < haveVersion ||
			(stateVersion == haveVersion && observedAt.Before(priorTime)) ||
			(providers.QuotaConfidence(latestConfidence).IsConfirmed() && !fact.Confidence.IsConfirmed()) {
			return false, nil
		}
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO quota_facts (
  account_id, state_version, observed_at, unit, remaining, total, windows, packages,
  reset_at, fetched_at, source, confidence, raw_payload_hash, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		accountID, stateVersion, formatTime(observedAt), strings.TrimSpace(fact.Unit), remaining, total,
		windows, packages, strings.TrimSpace(fact.ResetAt), strings.TrimSpace(fact.FetchedAt),
		strings.TrimSpace(fact.Source), string(fact.Confidence), strings.TrimSpace(fact.RawPayloadHash),
		formatTime(createdAt))
	if err != nil {
		return false, fmt.Errorf("insert quota fact: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit quota fact: %w", err)
	}
	return true, nil
}

// LatestQuotaFact returns the newest persisted quota fact for one account.
func (s *Store) LatestQuotaFact(ctx context.Context, accountID string) (QuotaFactRecord, error) {
	if s == nil || s.readHandle() == nil {
		return QuotaFactRecord{}, fmt.Errorf("sqlite store unavailable")
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return QuotaFactRecord{}, fmt.Errorf("quota fact account id required")
	}
	var (
		record                          QuotaFactRecord
		observed, created               string
		unit, resetAt, fetchedAt        string
		source, confidence, payloadHash string
		remaining, total                *float64
		windows, packages               []byte
	)
	err := s.readHandle().QueryRowContext(ctx, `
SELECT id, account_id, state_version, observed_at, unit, remaining, total, windows, packages,
       reset_at, fetched_at, source, confidence, raw_payload_hash, created_at
FROM quota_facts WHERE account_id = ?
ORDER BY state_version DESC, observed_at DESC, id DESC LIMIT 1`, accountID).
		Scan(&record.ID, &record.AccountID, &record.StateVersion, &observed, &unit, &remaining, &total,
			&windows, &packages, &resetAt, &fetchedAt, &source, &confidence, &payloadHash, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return QuotaFactRecord{}, sql.ErrNoRows
	}
	if err != nil {
		return QuotaFactRecord{}, fmt.Errorf("read latest quota fact: %w", err)
	}
	record.ObservedAt = parseTime(observed)
	record.CreatedAt = parseTime(created)
	record.Fact = providers.QuotaFact{
		Unit:           unit,
		Remaining:      remaining,
		Total:          total,
		ResetAt:        resetAt,
		FetchedAt:      fetchedAt,
		Source:         source,
		Confidence:     providers.QuotaConfidence(confidence).Effective(),
		RawPayloadHash: payloadHash,
	}
	if len(windows) > 0 {
		if err := json.Unmarshal(windows, &record.Fact.Windows); err != nil {
			return QuotaFactRecord{}, fmt.Errorf("decode quota fact windows: %w", err)
		}
	}
	if len(packages) > 0 {
		if err := json.Unmarshal(packages, &record.Fact.Packages); err != nil {
			return QuotaFactRecord{}, fmt.Errorf("decode quota fact packages: %w", err)
		}
	}
	return record, nil
}

// PruneQuotaFacts deletes observations older than before while preserving the
// newest fact for every account, which acts as the durable confidence floor.
func (s *Store) PruneQuotaFacts(ctx context.Context, before time.Time) (int64, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("sqlite store unavailable")
	}
	if before.IsZero() {
		before = time.Now().UTC()
	} else {
		before = before.UTC()
	}
	result, err := s.db.ExecContext(ctx, `
DELETE FROM quota_facts AS old
WHERE old.observed_at < ?
  AND EXISTS (
    SELECT 1 FROM quota_facts AS newer
    WHERE newer.account_id = old.account_id
      AND (
        newer.state_version > old.state_version
        OR (newer.state_version = old.state_version AND newer.observed_at > old.observed_at)
        OR (newer.state_version = old.state_version AND newer.observed_at = old.observed_at AND newer.id > old.id)
      )
  )`, formatTime(before))
	if err != nil {
		return 0, fmt.Errorf("prune quota facts: %w", err)
	}
	changed, _ := result.RowsAffected()
	return changed, nil
}
