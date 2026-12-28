package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrStateEventNotFound = errors.New("state event not found")

// StateEvent is one ordered state observation. StateVersion is monotonic per
// (Scope, EntityID); ObservedAt, Source, and Epoch are preserved exactly so a
// runtime AccountStateMachine can replay or reject stale observations after a
// restart. AccountID is a convenience field for the common account scope.
type StateEvent struct {
	ID           int64     `json:"id"`
	Scope        string    `json:"scope"`
	EntityID     string    `json:"entity_id"`
	AccountID    string    `json:"account_id,omitempty"`
	StateVersion uint64    `json:"state_version"`
	ObservedAt   time.Time `json:"observed_at"`
	Source       string    `json:"source"`
	Epoch        uint64    `json:"epoch"`
	EventType    string    `json:"event_type"`
	Payload      []byte    `json:"payload,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

func normalizeStateEvent(event StateEvent) (StateEvent, error) {
	event.Scope = strings.TrimSpace(event.Scope)
	event.EntityID = strings.TrimSpace(event.EntityID)
	event.AccountID = strings.TrimSpace(event.AccountID)
	if event.EntityID == "" {
		event.EntityID = event.AccountID
	}
	if event.Scope == "" {
		if event.AccountID != "" {
			event.Scope = "account"
		} else {
			event.Scope = "default"
		}
	}
	if event.EntityID == "" {
		return StateEvent{}, fmt.Errorf("state event entity id required")
	}
	if event.ObservedAt.IsZero() {
		event.ObservedAt = time.Now().UTC()
	} else {
		event.ObservedAt = event.ObservedAt.UTC()
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	} else {
		event.CreatedAt = event.CreatedAt.UTC()
	}
	event.Source = strings.TrimSpace(event.Source)
	event.EventType = strings.TrimSpace(event.EventType)
	return event, nil
}

// AppendStateEvent persists one state observation if its StateVersion is newer
// than every existing version for (Scope, EntityID). StateVersion == 0 asks the
// store to allocate the next version. Stale or duplicate observations return
// (false, nil) without modifying the ledger.
func (s *Store) AppendStateEvent(ctx context.Context, event StateEvent) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("sqlite store unavailable")
	}
	event, err := normalizeStateEvent(event)
	if err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin state event append: %w", err)
	}
	defer tx.Rollback()
	var current uint64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(state_version), 0) FROM state_events WHERE scope = ? AND entity_id = ?`,
		event.Scope, event.EntityID).Scan(&current); err != nil {
		return false, fmt.Errorf("read latest state version: %w", err)
	}
	if event.StateVersion == 0 {
		event.StateVersion = current + 1
	} else if event.StateVersion <= current {
		return false, nil
	}
	accountID := event.AccountID
	if accountID == "" && event.Scope == "account" {
		accountID = event.EntityID
	}
	result, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO state_events (
  scope, entity_id, account_id, state_version, observed_at, source, epoch, event_type, payload, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		event.Scope, event.EntityID, accountID, event.StateVersion, formatTime(event.ObservedAt), event.Source,
		event.Epoch, event.EventType, event.Payload, formatTime(event.CreatedAt))
	if err != nil {
		return false, fmt.Errorf("append state event: %w", err)
	}
	inserted, _ := result.RowsAffected()
	if inserted == 0 {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit state event: %w", err)
	}
	return true, nil
}

// SaveStateEvent is the error-only alias for AppendStateEvent.
func (s *Store) SaveStateEvent(ctx context.Context, event StateEvent) error {
	_, err := s.AppendStateEvent(ctx, event)
	return err
}

// ListStateEvents returns events for one entity in ascending state_version
// order. limit defaults to 100 and is capped at 1000.
func (s *Store) ListStateEvents(ctx context.Context, scope, entityID string, afterVersion uint64, limit int) ([]StateEvent, error) {
	scope = strings.TrimSpace(scope)
	entityID = strings.TrimSpace(entityID)
	if scope == "" {
		scope = "default"
	}
	if entityID == "" {
		return nil, fmt.Errorf("state event entity id required")
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	rows, err := s.readHandle().QueryContext(ctx, `
SELECT id, scope, entity_id, account_id, state_version, observed_at, source, epoch, event_type, payload, created_at
FROM state_events
WHERE scope = ? AND entity_id = ? AND state_version > ?
ORDER BY state_version ASC, id ASC
LIMIT ?`, scope, entityID, afterVersion, limit)
	if err != nil {
		return nil, fmt.Errorf("list state events: %w", err)
	}
	defer rows.Close()
	events := make([]StateEvent, 0, limit)
	for rows.Next() {
		event, err := scanStateEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

// ListAccountStateEvents is a convenience wrapper for scope="account".
func (s *Store) ListAccountStateEvents(ctx context.Context, accountID string, afterVersion uint64, limit int) ([]StateEvent, error) {
	return s.ListStateEvents(ctx, "account", accountID, afterVersion, limit)
}

// LatestStateVersion returns the newest persisted version for one entity, or
// zero when no event exists yet.
func (s *Store) LatestStateVersion(ctx context.Context, scope, entityID string) (uint64, error) {
	scope = strings.TrimSpace(scope)
	entityID = strings.TrimSpace(entityID)
	if scope == "" {
		scope = "default"
	}
	if entityID == "" {
		return 0, fmt.Errorf("state event entity id required")
	}
	var version uint64
	if err := s.readHandle().QueryRowContext(ctx, `SELECT COALESCE(MAX(state_version), 0) FROM state_events WHERE scope = ? AND entity_id = ?`,
		scope, entityID).Scan(&version); err != nil {
		return 0, fmt.Errorf("read latest state version: %w", err)
	}
	return version, nil
}

// GetStateVersion is an alias for LatestStateVersion.
func (s *Store) GetStateVersion(ctx context.Context, scope, entityID string) (uint64, error) {
	return s.LatestStateVersion(ctx, scope, entityID)
}

// LatestStateEvent returns the newest event for one entity.
func (s *Store) LatestStateEvent(ctx context.Context, scope, entityID string) (StateEvent, error) {
	scope = strings.TrimSpace(scope)
	entityID = strings.TrimSpace(entityID)
	if scope == "" {
		scope = "default"
	}
	if entityID == "" {
		return StateEvent{}, fmt.Errorf("state event entity id required")
	}
	row := s.readHandle().QueryRowContext(ctx, `
SELECT id, scope, entity_id, account_id, state_version, observed_at, source, epoch, event_type, payload, created_at
FROM state_events WHERE scope = ? AND entity_id = ?
ORDER BY state_version DESC, id DESC LIMIT 1`, scope, entityID)
	event, err := scanStateEvent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return StateEvent{}, ErrStateEventNotFound
	}
	if err != nil {
		return StateEvent{}, fmt.Errorf("get latest state event: %w", err)
	}
	return event, nil
}

// PruneStateEvents deletes observations older than before. A zero before uses
// the current clock.
func (s *Store) PruneStateEvents(ctx context.Context, before time.Time) (int64, error) {
	if before.IsZero() {
		before = time.Now().UTC()
	} else {
		before = before.UTC()
	}
	// Never prune the newest observation for an entity: state_version is a
	// monotonic fence across restarts, and deleting the only high-water mark
	// would let an old event be accepted again as version 1.
	result, err := s.db.ExecContext(ctx, `
DELETE FROM state_events AS old
WHERE old.observed_at < ?
  AND EXISTS (
    SELECT 1 FROM state_events AS newer
    WHERE newer.scope = old.scope
      AND newer.entity_id = old.entity_id
      AND (
        newer.state_version > old.state_version
        OR (newer.state_version = old.state_version AND newer.id > old.id)
      )
  )`, formatTime(before))
	if err != nil {
		return 0, fmt.Errorf("prune state events: %w", err)
	}
	changed, _ := result.RowsAffected()
	return changed, nil
}

// PruneStateEventsToLimit keeps only the newest keepPerEntity events for each
// entity. Only the newest event per entity is ever read back (it restores the
// account baseline at boot), so every older payload is dead weight, and each
// one carries a full account snapshot dominated by the model catalog. An
// age-based window alone cannot bound this ledger: a high observation rate
// outgrows any fixed window. A per-entity cap bounds it by size instead.
//
// keepPerEntity <= 0 disables the cap. The newest event per entity is always
// retained, so the version fence survives.
func (s *Store) PruneStateEventsToLimit(ctx context.Context, keepPerEntity int) (int64, error) {
	if keepPerEntity <= 0 {
		return 0, nil
	}
	result, err := s.db.ExecContext(ctx, `
DELETE FROM state_events
WHERE id NOT IN (
  SELECT id FROM (
    SELECT id, ROW_NUMBER() OVER (
      PARTITION BY scope, entity_id
      ORDER BY state_version DESC, id DESC
    ) AS rank
    FROM state_events
  )
  WHERE rank <= ?
)`, keepPerEntity)
	if err != nil {
		return 0, fmt.Errorf("prune state events to limit: %w", err)
	}
	changed, _ := result.RowsAffected()
	return changed, nil
}

// PurgeStateEventsBefore is an alias for PruneStateEvents.
func (s *Store) PurgeStateEventsBefore(ctx context.Context, before time.Time) (int64, error) {
	return s.PruneStateEvents(ctx, before)
}

func scanStateEvent(row rowScanner) (StateEvent, error) {
	var (
		event             StateEvent
		observed, created string
		payload           []byte
	)
	err := row.Scan(&event.ID, &event.Scope, &event.EntityID, &event.AccountID, &event.StateVersion, &observed,
		&event.Source, &event.Epoch, &event.EventType, &payload, &created)
	if err != nil {
		return StateEvent{}, err
	}
	event.ObservedAt = parseTime(observed)
	event.CreatedAt = parseTime(created)
	event.Payload = append([]byte(nil), payload...)
	if event.AccountID == "" && event.Scope == "account" {
		event.AccountID = event.EntityID
	}
	return event, nil
}
