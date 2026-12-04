package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// GetMaintenance returns the background bookkeeping for one account. A missing
// row is a zero state, not an error: every account starts with no history.
func (s *Store) GetMaintenance(ctx context.Context, accountID string) (accounts.MaintenanceState, error) {
	state := accounts.MaintenanceState{AccountID: strings.TrimSpace(accountID)}
	err := s.db.QueryRowContext(ctx, `
SELECT last_refresh_at, refresh_failures, last_probe_at, probe_failures, quota_refresh_minutes
FROM account_maintenance WHERE account_id = ?`, state.AccountID).
		Scan(&state.LastRefreshAt, &state.RefreshFailures, &state.LastProbeAt, &state.ProbeFailures, &state.QuotaRefreshMins)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return accounts.MaintenanceState{}, fmt.Errorf("get maintenance account=%s: %w", accountID, err)
	}
	return state, nil
}

// ListMaintenance returns every stored maintenance row. The console task view
// and the runtime sweeps merge this with the account list in one query instead
// of calling GetMaintenance per account.
func (s *Store) ListMaintenance(ctx context.Context) ([]accounts.MaintenanceState, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT account_id, last_refresh_at, refresh_failures, last_probe_at, probe_failures, quota_refresh_minutes
FROM account_maintenance ORDER BY account_id`)
	if err != nil {
		return nil, fmt.Errorf("list maintenance: %w", err)
	}
	defer rows.Close()
	states := make([]accounts.MaintenanceState, 0)
	for rows.Next() {
		var state accounts.MaintenanceState
		if err := rows.Scan(&state.AccountID, &state.LastRefreshAt, &state.RefreshFailures, &state.LastProbeAt, &state.ProbeFailures, &state.QuotaRefreshMins); err != nil {
			return nil, fmt.Errorf("scan maintenance: %w", err)
		}
		states = append(states, state)
	}
	return states, rows.Err()
}

// SaveMaintenanceRefresh records a renewal attempt and its consecutive failure
// count. failures resets to zero on success.
func (s *Store) SaveMaintenanceRefresh(ctx context.Context, accountID string, at time.Time, failures int) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if failures < 0 {
		failures = 0
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO account_maintenance (account_id, last_refresh_at, refresh_failures)
VALUES (?, ?, ?)
ON CONFLICT(account_id) DO UPDATE SET
  last_refresh_at = excluded.last_refresh_at,
  refresh_failures = excluded.refresh_failures`,
		strings.TrimSpace(accountID), formatTime(at), failures)
	if err != nil {
		return fmt.Errorf("save maintenance refresh account=%s: %w", accountID, err)
	}
	return nil
}

// SaveMaintenanceProbe records a liveness probe and its consecutive failure
// count.
func (s *Store) SaveMaintenanceProbe(ctx context.Context, accountID string, at time.Time, failures int) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if failures < 0 {
		failures = 0
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO account_maintenance (account_id, last_probe_at, probe_failures)
VALUES (?, ?, ?)
ON CONFLICT(account_id) DO UPDATE SET
  last_probe_at = excluded.last_probe_at,
  probe_failures = excluded.probe_failures`,
		strings.TrimSpace(accountID), formatTime(at), failures)
	if err != nil {
		return fmt.Errorf("save maintenance probe account=%s: %w", accountID, err)
	}
	return nil
}

// SetMaintenanceQuotaMinutes stores an account-scoped quota refresh interval.
// Zero defers to the provider policy and then to the global default.
func (s *Store) SetMaintenanceQuotaMinutes(ctx context.Context, accountID string, minutes int) error {
	if minutes < 0 {
		minutes = 0
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO account_maintenance (account_id, quota_refresh_minutes)
VALUES (?, ?)
ON CONFLICT(account_id) DO UPDATE SET quota_refresh_minutes = excluded.quota_refresh_minutes`,
		strings.TrimSpace(accountID), minutes)
	if err != nil {
		return fmt.Errorf("save maintenance quota minutes account=%s: %w", accountID, err)
	}
	return nil
}
