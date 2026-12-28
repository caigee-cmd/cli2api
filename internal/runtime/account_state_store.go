package runtime

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/store"
)

// storeStateEventBackend is the subset of internal/store.StateEventStore
// needed by the runtime state machine. The interface lives here so runtime can
// depend on the persistence contract without making account_state.go import
// SQLite implementation details.
type storeStateEventBackend interface {
	AppendStateEvent(ctx context.Context, event store.StateEvent) (bool, error)
	LatestStateVersion(ctx context.Context, scope, entityID string) (uint64, error)
}

type storeStateEventReader interface {
	LatestStateEvent(ctx context.Context, scope, entityID string) (store.StateEvent, error)
}

// storeAccountStateEvents adapts the SQLite state-event ledger to the
// runtime's store-neutral AccountStateEventStore seam. NewManager installs it
// automatically when its AccountStore is backed by *store.Store.
type storeAccountStateEvents struct {
	writer storeStateEventBackend
	reader storeStateEventReader
}

func adaptAccountStateEventStore(backend AccountStore) AccountStateEventStore {
	if backend == nil {
		return nil
	}
	if sink, ok := backend.(AccountStateEventStore); ok {
		return sink
	}
	writer, ok := backend.(storeStateEventBackend)
	if !ok {
		return nil
	}
	reader, _ := backend.(storeStateEventReader)
	return &storeAccountStateEvents{writer: writer, reader: reader}
}

func (s *storeAccountStateEvents) AppendAccountStateEvent(ctx context.Context, record AccountStateEventRecord) (bool, error) {
	if s == nil || s.writer == nil {
		return false, nil
	}
	return s.writer.AppendStateEvent(ctx, store.StateEvent{
		Scope:        record.Scope,
		EntityID:     record.EntityID,
		AccountID:    record.AccountID,
		StateVersion: record.StateVersion,
		ObservedAt:   record.ObservedAt,
		Source:       record.Source,
		Epoch:        record.Epoch,
		EventType:    record.EventType,
		Payload:      append([]byte(nil), record.Payload...),
	})
}

func (s *storeAccountStateEvents) LatestAccountStateVersion(ctx context.Context, accountID string) (uint64, error) {
	if s == nil || s.writer == nil {
		return 0, nil
	}
	return s.writer.LatestStateVersion(ctx, "account", accountID)
}

func (s *storeAccountStateEvents) LatestAccountStateEvent(ctx context.Context, accountID string) (AccountStateEventRecord, bool, error) {
	if s == nil || s.reader == nil {
		return AccountStateEventRecord{}, false, nil
	}
	event, err := s.reader.LatestStateEvent(ctx, "account", accountID)
	if errors.Is(err, store.ErrStateEventNotFound) {
		return AccountStateEventRecord{}, false, nil
	}
	if err != nil {
		return AccountStateEventRecord{}, false, err
	}
	return AccountStateEventRecord{
		Scope:        event.Scope,
		EntityID:     event.EntityID,
		AccountID:    event.AccountID,
		StateVersion: event.StateVersion,
		ObservedAt:   event.ObservedAt,
		Source:       event.Source,
		Epoch:        event.Epoch,
		EventType:    event.EventType,
		Payload:      append([]byte(nil), event.Payload...),
	}, true, nil
}

// quotaFactStore is the narrow persistence seam for provider-neutral quota
// facts. *store.Store implements it; other AccountStore implementations keep
// the existing quota_json behavior without extra requirements.
type quotaFactStore interface {
	SaveQuotaFact(ctx context.Context, accountID string, stateVersion uint64, observedAt time.Time, fact providers.QuotaFact) (bool, error)
	LatestQuotaFact(ctx context.Context, accountID string) (store.QuotaFactRecord, error)
}

func (s *storeAccountStateEvents) LatestQuotaFact(ctx context.Context, accountID string) (store.QuotaFactRecord, error) {
	if factStore, ok := s.writer.(quotaFactStore); ok {
		return factStore.LatestQuotaFact(ctx, accountID)
	}
	return store.QuotaFactRecord{}, fmt.Errorf("quota fact store unavailable")
}
