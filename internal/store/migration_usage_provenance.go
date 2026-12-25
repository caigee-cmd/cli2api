package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// 051 is appended through init so previously published migration SQL bytes
// and checksums remain unchanged. Its canonical SQL is checksummed like every
// earlier migration; applyUsageProvenanceCheckinContract tolerates databases
// that already have part of these columns from a pre-release build.
const usageProvenanceCheckinContractFilename = "051_usage_provenance_checkin_contract.sql"

const usageProvenanceCheckinContractSQL = `
ALTER TABLE request_usage_details ADD COLUMN value REAL;
ALTER TABLE request_usage_details ADD COLUMN source TEXT NOT NULL DEFAULT '';
ALTER TABLE request_usage_details ADD COLUMN estimated INTEGER NOT NULL DEFAULT 0;
ALTER TABLE request_usage_details ADD COLUMN reconciled INTEGER NOT NULL DEFAULT 0;
ALTER TABLE checkin_records ADD COLUMN provider_request_id TEXT NOT NULL DEFAULT '';
ALTER TABLE checkin_records ADD COLUMN reward REAL;
ALTER TABLE checkin_records ADD COLUMN verified_at TEXT NOT NULL DEFAULT '';
ALTER TABLE checkin_records ADD COLUMN failure_reason TEXT NOT NULL DEFAULT '';`

func init() {
	sqliteMigrations = append(sqliteMigrations, sqliteMigration{
		filename: usageProvenanceCheckinContractFilename,
		sql:      usageProvenanceCheckinContractSQL,
		apply:    applyUsageProvenanceCheckinContract,
	})
}
func applyUsageProvenanceCheckinContract(ctx context.Context, tx *sql.Tx) error {
	columns := []struct {
		table      string
		name       string
		definition string
	}{
		{"request_usage_details", "value", "value REAL"},
		{"request_usage_details", "source", "source TEXT NOT NULL DEFAULT ''"},
		{"request_usage_details", "estimated", "estimated INTEGER NOT NULL DEFAULT 0"},
		{"request_usage_details", "reconciled", "reconciled INTEGER NOT NULL DEFAULT 0"},
		{"checkin_records", "provider_request_id", "provider_request_id TEXT NOT NULL DEFAULT ''"},
		{"checkin_records", "reward", "reward REAL"},
		{"checkin_records", "verified_at", "verified_at TEXT NOT NULL DEFAULT ''"},
		{"checkin_records", "failure_reason", "failure_reason TEXT NOT NULL DEFAULT ''"},
	}
	for _, column := range columns {
		exists, err := sqliteTableColumnExists(ctx, tx, column.table, column.name)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE `+column.table+` ADD COLUMN `+column.definition); err != nil {
			return fmt.Errorf("apply %s: %w", usageProvenanceCheckinContractFilename, err)
		}
	}
	return nil
}

func sqliteTableColumnExists(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid        int
			name       string
			typ        string
			notNull    int
			defaultVal any
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultVal, &primaryKey); err != nil {
			return false, err
		}
		if strings.EqualFold(name, column) {
			return true, nil
		}
	}
	return false, rows.Err()
}
