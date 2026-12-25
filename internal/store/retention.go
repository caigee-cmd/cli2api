package store

import (
	"context"
	"fmt"
	"time"
)

// DefaultCheckinRetentionDays is the default check-in history window required
// by the credential/state retention contract. Account latest status and
// summary columns remain on accounts even after old history rows are pruned.
const DefaultCheckinRetentionDays = 730

// PurgeCheckinRecords removes check-in history older than olderThan. The
// migration adds checkin_records(created_at) so this cleanup is a bounded
// index range delete instead of a full table scan. A non-positive window uses
// the 730-day default; callers must not shorten it accidentally through the
// request-log retention setting.
func (s *Store) PurgeCheckinRecords(ctx context.Context, olderThan time.Duration) (int64, error) {
	if olderThan <= 0 {
		olderThan = DefaultCheckinRetentionDays * 24 * time.Hour
	}
	return s.PruneCheckinRecords(ctx, time.Now().UTC().Add(-olderThan))
}

// PruneCheckinRecords deletes check-in history created strictly before before.
func (s *Store) PruneCheckinRecords(ctx context.Context, before time.Time) (int64, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("sqlite store unavailable")
	}
	if before.IsZero() {
		before = time.Now().UTC()
	} else {
		before = before.UTC()
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM checkin_records WHERE created_at < ?`, formatTime(before))
	if err != nil {
		return 0, fmt.Errorf("prune checkin records: %w", err)
	}
	changed, _ := result.RowsAffected()
	return changed, nil
}
