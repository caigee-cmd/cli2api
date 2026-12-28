package store

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

func TestStateEventStoreOrdersVersionsAndRejectsStale(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	base := time.Date(2026, 12, 24, 13, 0, 0, 0, time.UTC)

	applied, err := store.AppendStateEvent(ctx, StateEvent{
		Scope: "account", EntityID: "acc-1", ObservedAt: base, Source: "probe", Epoch: 1,
		EventType: "quota", Payload: []byte(`{"remaining":10}`),
	})
	if err != nil || !applied {
		t.Fatalf("append auto version applied=%v err=%v", applied, err)
	}
	version, err := store.LatestStateVersion(ctx, "account", "acc-1")
	if err != nil || version != 1 {
		t.Fatalf("latest version = %d err=%v", version, err)
	}

	applied, err = store.AppendStateEvent(ctx, StateEvent{
		AccountID: "acc-1", StateVersion: 2, ObservedAt: base.Add(time.Second), Source: "checkin", Epoch: 2,
		EventType: "checkin", Payload: []byte("second"),
	})
	if err != nil || !applied {
		t.Fatalf("append explicit version applied=%v err=%v", applied, err)
	}
	// Stale and duplicate versions are ignored, not errors.
	applied, err = store.AppendStateEvent(ctx, StateEvent{
		Scope: "account", EntityID: "acc-1", StateVersion: 1, ObservedAt: base.Add(2 * time.Second),
		Source: "late", EventType: "quota",
	})
	if err != nil || applied {
		t.Fatalf("stale append applied=%v err=%v", applied, err)
	}
	applied, err = store.AppendStateEvent(ctx, StateEvent{
		Scope: "account", EntityID: "acc-1", StateVersion: 2, ObservedAt: base.Add(3 * time.Second),
		Source: "duplicate", EventType: "quota",
	})
	if err != nil || applied {
		t.Fatalf("duplicate append applied=%v err=%v", applied, err)
	}
	applied, err = store.AppendStateEvent(ctx, StateEvent{
		Scope: "account", EntityID: "acc-1", ObservedAt: base.Add(4 * time.Second),
		Source: "probe", Epoch: 3, EventType: "health",
	})
	if err != nil || !applied {
		t.Fatalf("auto third append applied=%v err=%v", applied, err)
	}

	events, err := store.ListStateEvents(ctx, "account", "acc-1", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 {
		t.Fatalf("events = %d, want 3", len(events))
	}
	for i, event := range events {
		if event.StateVersion != uint64(i+1) {
			t.Fatalf("events[%d].version = %d", i, event.StateVersion)
		}
		if event.AccountID != "acc-1" {
			t.Fatalf("events[%d].account_id = %q", i, event.AccountID)
		}
	}
	if !bytes.Equal(events[0].Payload, []byte(`{"remaining":10}`)) || events[0].Source != "probe" || events[0].Epoch != 1 {
		t.Fatalf("first event = %+v", events[0])
	}
	after, err := store.ListStateEvents(ctx, "account", "acc-1", 1, 1)
	if err != nil || len(after) != 1 || after[0].StateVersion != 2 {
		t.Fatalf("after version 1 = %+v err=%v", after, err)
	}
	latest, err := store.LatestStateEvent(ctx, "account", "acc-1")
	if err != nil || latest.StateVersion != 3 || latest.EventType != "health" {
		t.Fatalf("latest = %+v err=%v", latest, err)
	}
	if _, err := store.LatestStateEvent(ctx, "account", "missing"); !errors.Is(err, ErrStateEventNotFound) {
		t.Fatalf("missing latest error = %v", err)
	}

	// Other entities are isolated.
	if _, err := store.LatestStateVersion(ctx, "account", "acc-2"); err != nil {
		t.Fatal(err)
	}
	if version, _ := store.LatestStateVersion(ctx, "account", "acc-2"); version != 0 {
		t.Fatalf("acc-2 version = %d", version)
	}
}

func TestStateEventPruneKeepsNewerObservations(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	base := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	for i, observed := range []time.Time{base.Add(-2 * time.Hour), base.Add(-time.Hour), base} {
		if err := store.SaveStateEvent(ctx, StateEvent{
			Scope: "account", EntityID: "acc", StateVersion: uint64(i + 1), ObservedAt: observed,
			Source: "probe", EventType: "quota",
		}); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := store.PruneStateEvents(ctx, base.Add(-30*time.Minute))
	if err != nil || deleted != 2 {
		t.Fatalf("prune deleted=%d err=%v", deleted, err)
	}
	events, err := store.ListStateEvents(ctx, "account", "acc", 0, 10)
	if err != nil || len(events) != 1 || events[0].StateVersion != 3 {
		t.Fatalf("remaining events = %+v err=%v", events, err)
	}
	if version, err := store.LatestStateVersion(ctx, "account", "acc"); err != nil || version != 3 {
		t.Fatalf("latest version after prune = %d err=%v", version, err)
	}
}

func TestStateEventPrunePreservesHighWaterVersionWhenAllRowsAreOld(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	base := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	for i, version := range []uint64{1, 2, 5} {
		if err := store.SaveStateEvent(ctx, StateEvent{
			Scope: "account", EntityID: "acc-old", StateVersion: version,
			ObservedAt: base.Add(-time.Duration(3-i) * time.Hour), Source: "probe", EventType: "quota",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveStateEvent(ctx, StateEvent{
		Scope: "account", EntityID: "acc-other", StateVersion: 9,
		ObservedAt: base.Add(-4 * time.Hour), Source: "probe", EventType: "health",
	}); err != nil {
		t.Fatal(err)
	}
	deleted, err := store.PruneStateEvents(ctx, base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Fatalf("prune deleted = %d, want 2 older observations", deleted)
	}
	for entity, want := range map[string]uint64{"acc-old": 5, "acc-other": 9} {
		version, err := store.LatestStateVersion(ctx, "account", entity)
		if err != nil || version != want {
			t.Fatalf("%s latest version = %d err=%v, want %d", entity, version, err, want)
		}
	}
	applied, err := store.AppendStateEvent(ctx, StateEvent{
		Scope: "account", EntityID: "acc-old", StateVersion: 4,
		ObservedAt: base, Source: "late", EventType: "quota",
	})
	if err != nil || applied {
		t.Fatalf("stale version after prune applied=%v err=%v", applied, err)
	}
	applied, err = store.AppendStateEvent(ctx, StateEvent{
		Scope: "account", EntityID: "acc-old", ObservedAt: base.Add(time.Minute), Source: "probe", EventType: "quota",
	})
	if err != nil || !applied {
		t.Fatalf("auto version after prune applied=%v err=%v", applied, err)
	}
	if version, err := store.LatestStateVersion(ctx, "account", "acc-old"); err != nil || version != 6 {
		t.Fatalf("latest version after auto append = %d err=%v, want 6", version, err)
	}
}

// The per-entity cap must bound the ledger by size, not only by age. Only the
// newest event per entity is read back, so keeping a small history is enough and
// the table cannot grow with the observation rate.
func TestPruneStateEventsToLimitKeepsNewestPerEntity(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	base := time.Date(2026, 12, 24, 13, 0, 0, 0, time.UTC)

	const perEntity = 12
	for _, entity := range []string{"acc-1", "acc-2"} {
		for i := 0; i < perEntity; i++ {
			applied, err := store.AppendStateEvent(ctx, StateEvent{
				Scope: "account", EntityID: entity, ObservedAt: base.Add(time.Duration(i) * time.Second),
				Source: "probe", Epoch: 1, EventType: "quota", Payload: []byte(`{"remaining":10}`),
			})
			if err != nil || !applied {
				t.Fatalf("append %s#%d applied=%v err=%v", entity, i, applied, err)
			}
		}
	}

	// A non-positive cap must be a no-op rather than deleting everything.
	if pruned, err := store.PruneStateEventsToLimit(ctx, 0); err != nil || pruned != 0 {
		t.Fatalf("disabled cap pruned=%d err=%v", pruned, err)
	}

	pruned, err := store.PruneStateEventsToLimit(ctx, 3)
	if err != nil {
		t.Fatalf("prune to limit: %v", err)
	}
	if pruned != (perEntity-3)*2 {
		t.Fatalf("pruned %d rows, want %d", pruned, (perEntity-3)*2)
	}

	for _, entity := range []string{"acc-1", "acc-2"} {
		events, err := store.ListStateEvents(ctx, "account", entity, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 3 {
			t.Fatalf("%s kept %d events, want 3", entity, len(events))
		}
		// The retained rows must be the newest ones, and the version fence must
		// still be the highest version ever written.
		want := uint64(perEntity)
		if got := events[len(events)-1].StateVersion; got != want {
			t.Fatalf("%s newest retained version = %d, want %d", entity, got, want)
		}
		version, err := store.LatestStateVersion(ctx, "account", entity)
		if err != nil {
			t.Fatal(err)
		}
		if version != want {
			t.Fatalf("%s version fence = %d, want %d", entity, version, want)
		}
	}
}

// Pruning to a limit must never drop the newest event, because it is the only
// row that can restore the account baseline and carry the version fence.
func TestPruneStateEventsToLimitKeepsNewestWhenCapIsOne(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	base := time.Date(2026, 12, 24, 13, 0, 0, 0, time.UTC)

	for i := 0; i < 5; i++ {
		if _, err := store.AppendStateEvent(ctx, StateEvent{
			Scope: "account", EntityID: "acc-1", ObservedAt: base.Add(time.Duration(i) * time.Second),
			Source: "probe", Epoch: 1, EventType: "health", Payload: []byte(`{"ok":true}`),
		}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := store.PruneStateEventsToLimit(ctx, 1); err != nil {
		t.Fatalf("prune to limit: %v", err)
	}
	newest, err := store.LatestStateEvent(ctx, "account", "acc-1")
	if err != nil {
		t.Fatalf("newest event must survive a cap of one: %v", err)
	}
	if newest.StateVersion != 5 {
		t.Fatalf("newest version = %d, want 5", newest.StateVersion)
	}
}
