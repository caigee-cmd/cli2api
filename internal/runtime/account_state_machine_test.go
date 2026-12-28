package runtime

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func smTestQuota(total, remaining float64, fetchedAt string) *accounts.QuotaSnapshot {
	return &accounts.QuotaSnapshot{
		Total: total, Remaining: remaining, Used: total - remaining,
		Percentage: (total - remaining) / total * 100, Unit: "credits", FetchedAt: fetchedAt,
		Windows: []accounts.QuotaWindow{{ID: "credits", Total: total, Remaining: remaining, Unit: "credits"}},
	}
}

func TestAccountStateMachineFencesVersionsAndEpochs(t *testing.T) {
	now := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	machine := NewAccountStateMachine()
	machine.SetClock(func() time.Time { return now })
	ctx := context.Background()
	fetched := now.Format(time.RFC3339)

	snap, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventQuota, Version: 2, Epoch: 1,
		Source: AccountEventSourceProber,
		Quota:  &AccountQuotaObservation{Snapshot: smTestQuota(100, 50, fetched), Published: true},
	})
	if !accepted {
		t.Fatal("initial quota event was rejected")
	}
	if snap.StateVersion != 1 || snap.ObservedAt != now || snap.Source != AccountEventSourceProber || snap.Epoch != 1 {
		t.Fatalf("snapshot metadata = version %d observed %v source %q epoch %d", snap.StateVersion, snap.ObservedAt, snap.Source, snap.Epoch)
	}
	if snap.Quota == nil || snap.Quota.Snapshot == nil || snap.Quota.Snapshot.Remaining != 50 {
		t.Fatalf("quota facet = %+v", snap.Quota)
	}
	if snap.Quota.Fact == nil || snap.Quota.Fact.Remaining == nil || *snap.Quota.Fact.Remaining != 50 {
		t.Fatalf("quota fact = %+v", snap.Quota.Fact)
	}

	// A lower version for the same facet is stale and must be dropped.
	stale, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventQuota, Version: 1, Epoch: 1,
		Quota: &AccountQuotaObservation{Snapshot: smTestQuota(100, 1, fetched), Published: true},
	})
	if accepted {
		t.Fatal("stale quota version was accepted")
	}
	if stale.StateVersion != 1 || stale.Quota.Snapshot.Remaining != 50 {
		t.Fatalf("stale event mutated snapshot: %+v", stale)
	}

	// Same version with an equal/older observation is a duplicate.
	_, accepted = machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventQuota, Version: 2, Epoch: 1, ObservedAt: now,
		Quota: &AccountQuotaObservation{Snapshot: smTestQuota(100, 2, fetched), Published: true},
	})
	if accepted {
		t.Fatal("duplicate version with equal observed_at was accepted")
	}

	// Same version with a strictly newer observation is accepted.
	now = now.Add(time.Minute)
	fresher, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventQuota, Version: 2, Epoch: 1, ObservedAt: now,
		Quota: &AccountQuotaObservation{Snapshot: smTestQuota(100, 60, fetched), Published: true},
	})
	if !accepted || fresher.StateVersion != 2 || fresher.Quota.Snapshot.Remaining != 60 {
		t.Fatalf("fresher same-version event = accepted=%v snapshot=%+v", accepted, fresher)
	}

	// A different facet has its own version fence.
	checkinSnap, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventCheckin, Version: 1, Epoch: 1,
		Source: AccountEventSourceCheckin,
		Checkin: &AccountCheckinObservation{
			Status: "success", Message: "claimed", Source: "local", At: now, RewardCredits: 5,
		},
	})
	if !accepted || checkinSnap.StateVersion != 3 || checkinSnap.Checkin == nil || checkinSnap.Checkin.Status != "success" {
		t.Fatalf("checkin event = accepted=%v snapshot=%+v", accepted, checkinSnap)
	}
	if checkinSnap.Checkin.Contract == nil || checkinSnap.Checkin.Contract.VerifiedAt == "" || !checkinSnap.Checkin.Contract.CanWriteClaimTime() {
		t.Fatalf("claim contract = %+v", checkinSnap.Checkin.Contract)
	}

	// A higher epoch advances the fence and resets per-facet versions.
	now = now.Add(time.Minute)
	epochSnap, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventQuota, Version: 1, Epoch: 2,
		Quota: &AccountQuotaObservation{Snapshot: smTestQuota(100, 70, fetched), Published: true},
	})
	if !accepted || epochSnap.Epoch != 2 || epochSnap.StateVersion != 4 || epochSnap.Quota.Snapshot.Remaining != 70 {
		t.Fatalf("epoch advance = accepted=%v snapshot=%+v", accepted, epochSnap)
	}

	// An event from the previous epoch is dropped even with a higher version.
	_, accepted = machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventQuota, Version: 99, Epoch: 1,
		Quota: &AccountQuotaObservation{Snapshot: smTestQuota(100, 1, fetched), Published: true},
	})
	if accepted {
		t.Fatal("old epoch event was accepted")
	}

	// AdvanceEpoch fences the old epoch before any new event arrives.
	machine.AdvanceEpoch("acc", 3)
	_, accepted = machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventQuota, Version: 100, Epoch: 2,
		Quota: &AccountQuotaObservation{Snapshot: smTestQuota(100, 2, fetched), Published: true},
	})
	if accepted {
		t.Fatal("epoch 2 event accepted after AdvanceEpoch(3)")
	}
	afterAdvance, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventQuota, Version: 1, Epoch: 3,
		Quota: &AccountQuotaObservation{Snapshot: smTestQuota(100, 80, fetched), Published: true},
	})
	if !accepted || afterAdvance.Epoch != 3 || afterAdvance.Quota.Snapshot.Remaining != 80 {
		t.Fatalf("epoch 3 event = accepted=%v snapshot=%+v", accepted, afterAdvance)
	}
}

func TestAccountStateMachineReadOnlyQuotaIsIgnored(t *testing.T) {
	machine := NewAccountStateMachine()
	ctx := context.Background()
	_, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventQuota, Version: 1,
		Quota: &AccountQuotaObservation{Snapshot: smTestQuota(100, 50, ""), Published: false},
	})
	if accepted {
		t.Fatal("read-only quota probe changed state")
	}
	if _, ok := machine.Snapshot("acc"); ok {
		t.Fatal("read-only quota probe created account state")
	}
}

func TestAccountStateMachineSerializesPerAccountWithoutGlobalLock(t *testing.T) {
	machine := NewAccountStateMachine()
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	machine.SetObserver(func(snapshot AccountSnapshot, event AccountEvent) {
		if snapshot.AccountID != "a" {
			return
		}
		once.Do(func() {
			close(entered)
			<-release
		})
	})
	doneA := make(chan struct{})
	go func() {
		_, _ = machine.Apply(context.Background(), AccountEvent{
			AccountID: "a", Kind: AccountEventHealth, Source: AccountEventSourceProbe,
			Health: &AccountHealthObservation{Ready: true},
		})
		close(doneA)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("observer for account a did not start")
	}

	// A blocked observer for account a must not block account b.
	doneB := make(chan struct{})
	go func() {
		_, _ = machine.Apply(context.Background(), AccountEvent{
			AccountID: "b", Kind: AccountEventHealth, Source: AccountEventSourceProbe,
			Health: &AccountHealthObservation{Ready: true},
		})
		close(doneB)
	}()
	select {
	case <-doneB:
	case <-time.After(2 * time.Second):
		t.Fatal("account b apply was blocked by account a")
	}
	close(release)
	<-doneA

	// Concurrent unversioned events for one account are serialized: every
	// accepted event gets a distinct monotonic StateVersion and observers see
	// snapshots in order.
	const workers = 32
	var wg sync.WaitGroup
	var mu sync.Mutex
	seenVersions := make([]uint64, 0, workers)
	machine.SetObserver(func(snapshot AccountSnapshot, event AccountEvent) {
		if snapshot.AccountID != "serial" {
			return
		}
		mu.Lock()
		seenVersions = append(seenVersions, snapshot.StateVersion)
		mu.Unlock()
	})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, accepted := machine.Apply(context.Background(), AccountEvent{
				AccountID: "serial", Kind: AccountEventHealth, Source: AccountEventSourceProbe,
				Health: &AccountHealthObservation{Ready: i%2 == 0},
			})
			if !accepted {
				t.Errorf("unversioned event %d was rejected", i)
			}
		}(i)
	}
	wg.Wait()
	final, ok := machine.Snapshot("serial")
	if !ok || final.StateVersion != workers {
		t.Fatalf("final serial snapshot version = %d ok=%v, want %d", final.StateVersion, ok, workers)
	}
	if len(seenVersions) != workers {
		t.Fatalf("observer saw %d snapshots, want %d", len(seenVersions), workers)
	}
	for i, version := range seenVersions {
		if version != uint64(i+1) {
			t.Fatalf("observer version order = %v", seenVersions)
		}
	}
}

func TestAccountStateMachineSnapshotsAreImmutable(t *testing.T) {
	machine := NewAccountStateMachine()
	ctx := context.Background()
	input := smTestQuota(100, 50, "2026-12-24T01:00:00Z")
	_, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventQuota, Version: 1, Source: AccountEventSourceProber,
		Quota: &AccountQuotaObservation{Snapshot: input, Published: true},
	})
	if !accepted {
		t.Fatal("quota event rejected")
	}
	// Mutating the caller's snapshot after Apply must not change live state.
	input.Remaining = 1
	input.Windows[0].Remaining = 1
	live, _ := machine.Snapshot("acc")
	if live.Quota.Snapshot.Remaining != 50 || live.Quota.Snapshot.Windows[0].Remaining != 50 {
		t.Fatalf("live snapshot aliased caller input: %+v", live.Quota.Snapshot)
	}
	// Mutating a returned snapshot must not change live state.
	live.Quota.Snapshot.Remaining = 2
	live.Quota.Snapshot.Windows[0].Remaining = 2
	again, _ := machine.Snapshot("acc")
	if again.Quota.Snapshot.Remaining != 50 || again.Quota.Snapshot.Windows[0].Remaining != 50 {
		t.Fatalf("Snapshot() returned aliased state: %+v", again.Quota.Snapshot)
	}
	// The observer receives a clone too.
	machine.SetObserver(func(snapshot AccountSnapshot, event AccountEvent) {
		if snapshot.Quota != nil && snapshot.Quota.Snapshot != nil {
			snapshot.Quota.Snapshot.Remaining = 3
			snapshot.Quota.Snapshot.Windows[0].Remaining = 3
		}
	})
	_, accepted = machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventQuota, Version: 2, Source: AccountEventSourceProber,
		Quota: &AccountQuotaObservation{Snapshot: smTestQuota(100, 55, ""), Published: true},
	})
	if !accepted {
		t.Fatal("second quota event rejected")
	}
	final, _ := machine.Snapshot("acc")
	if final.Quota.Snapshot.Remaining != 55 || final.Quota.Snapshot.Windows[0].Remaining != 55 {
		t.Fatalf("observer mutation leaked into state: %+v", final.Quota.Snapshot)
	}
}

func TestAccountStateMachineRecordsEveryFacet(t *testing.T) {
	now := time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC)
	machine := NewAccountStateMachine()
	machine.SetClock(func() time.Time { return now })
	ctx := context.Background()
	observed := func(kind AccountEventKind, event AccountEvent) AccountSnapshot {
		t.Helper()
		event.AccountID = "acc"
		event.Kind = kind
		snap, accepted := machine.Apply(ctx, event)
		if !accepted {
			t.Fatalf("%s event rejected", kind)
		}
		if snap.Source == "" || snap.ObservedAt.IsZero() {
			t.Fatalf("%s snapshot missing provenance: %+v", kind, snap)
		}
		return snap
	}

	snap := observed(AccountEventQuota, AccountEvent{
		Version: 1, Source: AccountEventSourceWorker,
		Quota: &AccountQuotaObservation{Snapshot: smTestQuota(100, 40, now.Format(time.RFC3339)), Published: true},
	})
	if snap.Quota == nil || snap.Quota.Snapshot.Remaining != 40 {
		t.Fatalf("quota facet = %+v", snap.Quota)
	}

	snap = observed(AccountEventCheckinStatus, AccountEvent{
		Version: 1, Source: AccountEventSourceCheckinStatus,
		Checkin: &AccountCheckinObservation{Status: "already", Message: "upstream", Source: "upstream", SyncedAt: now},
	})
	if snap.Checkin == nil || snap.Checkin.Status != "already" || snap.Checkin.Source != "upstream" {
		t.Fatalf("checkin status facet = %+v", snap.Checkin)
	}
	if snap.Checkin.Contract == nil || snap.Checkin.Contract.CanWriteClaimTime() {
		t.Fatalf("status-only checkin contract must not write claim time: %+v", snap.Checkin.Contract)
	}

	snap = observed(AccountEventHealth, AccountEvent{
		Version: 1, Source: AccountEventSourceProbe,
		Health: &AccountHealthObservation{Ready: true, Hot: true, Restarts: 2, LastError: "", Status: "ready", UID: "uid-1"},
	})
	if snap.Health == nil || !snap.Health.Ready || !snap.Health.Hot || snap.Health.UID != "uid-1" {
		t.Fatalf("health facet = %+v", snap.Health)
	}

	snap = observed(AccountEventCatalog, AccountEvent{
		Version: 1, Source: AccountEventSourceCatalog,
		Catalog: &AccountCatalogObservation{
			Models:        []providers.ModelInfo{{PublicModel: "m1", NativeModel: "m1"}},
			ClientVersion: "1.0.0", VersionChannel: "kimi",
		},
	})
	if snap.Catalog == nil || len(snap.Catalog.Models) != 1 || snap.Catalog.ClientVersion != "1.0.0" {
		t.Fatalf("catalog facet = %+v", snap.Catalog)
	}

	snap = observed(AccountEventWorker, AccountEvent{
		Epoch: 2, Source: AccountEventSourceWorker,
		Worker: &AccountWorkerObservation{Runtime: "child_process", URL: "http://worker", State: "starting", Restarts: 1},
	})
	if snap.Worker == nil || snap.Worker.State != "starting" || snap.Worker.URL != "http://worker" || snap.Epoch != 2 {
		t.Fatalf("worker facet = %+v epoch=%d", snap.Worker, snap.Epoch)
	}

	deadline := now.Add(time.Hour)
	snap = observed(AccountEventCooldown, AccountEvent{
		Version: 7, Source: AccountEventSourcePool,
		Cooldown: &AccountCooldownObservation{
			UpstreamDownUntil: deadline, UpstreamKind: accounts.KindQuota, BackoffLevel: 1,
			ModelDownUntil: map[string]time.Time{"m1": deadline}, QuotaCooldownGeneration: 9,
		},
	})
	if snap.Cooldown == nil || snap.Cooldown.UpstreamKind != accounts.KindQuota || snap.Cooldown.ModelDownUntil["m1"] != deadline {
		t.Fatalf("cooldown facet = %+v", snap.Cooldown)
	}

	snap = observed(AccountEventRequest, AccountEvent{
		Source: AccountEventSourceRequest,
		Request: &AccountRequestObservation{
			Model: "m1", Kind: accounts.KindRateLimit, Cooldown: time.Minute, Message: "slow down", Success: false,
		},
	})
	if snap.Request == nil || snap.Request.Kind != accounts.KindRateLimit || snap.Request.Success {
		t.Fatalf("request facet = %+v", snap.Request)
	}
	if snap.StateVersion != 7 {
		t.Fatalf("state version = %d, want 7", snap.StateVersion)
	}
}

type smFakeStateEventStore struct {
	mu      sync.Mutex
	latest  map[string]uint64
	records []AccountStateEventRecord
}

func (s *smFakeStateEventStore) AppendAccountStateEvent(_ context.Context, record AccountStateEventRecord) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.latest == nil {
		s.latest = map[string]uint64{}
	}
	if record.StateVersion <= s.latest[record.AccountID] {
		return false, nil
	}
	s.latest[record.AccountID] = record.StateVersion
	s.records = append(s.records, record)
	return true, nil
}

func (s *smFakeStateEventStore) LatestAccountStateVersion(_ context.Context, accountID string) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.latest[accountID], nil
}

func TestAccountStateMachineEventStorePersistsAndRestoresVersion(t *testing.T) {
	store := &smFakeStateEventStore{latest: map[string]uint64{}}
	machine := NewAccountStateMachine()
	machine.SetEventStore(store)
	ctx := context.Background()

	if got := machine.BeginObservation("acc", AccountEventQuota); got != 1 {
		t.Fatalf("first observation version = %d, want 1", got)
	}
	if got := machine.BeginObservation("acc", AccountEventQuota); got != 2 {
		t.Fatalf("second observation version = %d, want 2", got)
	}
	snap, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventQuota, Version: 1, Source: AccountEventSourceProber,
		Quota: &AccountQuotaObservation{Snapshot: smTestQuota(100, 50, ""), Published: true},
	})
	if !accepted || snap.StateVersion != 1 {
		t.Fatalf("apply = accepted=%v snapshot=%+v", accepted, snap)
	}
	if got, _ := store.LatestAccountStateVersion(ctx, "acc"); got != 1 {
		t.Fatalf("durable latest version = %d, want 1", got)
	}
	if len(store.records) != 1 || store.records[0].EventType != string(AccountEventQuota) ||
		store.records[0].Scope != "account" || store.records[0].ObservedAt.IsZero() || len(store.records[0].Payload) == 0 {
		t.Fatalf("durable record = %+v", store.records)
	}

	// Pool-origin cooldown observations are already persisted by the pool
	// drainer and must not double-write the state-event ledger.
	_, accepted = machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventCooldown, Version: 3, Source: AccountEventSourcePool,
		Cooldown: &AccountCooldownObservation{LastKind: accounts.KindQuota},
	})
	if !accepted || len(store.records) != 1 {
		t.Fatalf("pool cooldown durable records = %d, want 1", len(store.records))
	}

	// A restarted machine loads the durable version baseline and continues
	// the sequence instead of being rejected as stale.
	restarted := NewAccountStateMachine()
	restarted.SetEventStore(store)
	next, accepted := restarted.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventQuota, Version: 2, Source: AccountEventSourceProber,
		Quota: &AccountQuotaObservation{Snapshot: smTestQuota(100, 70, ""), Published: true},
	})
	if !accepted || next.StateVersion != 2 {
		t.Fatalf("restarted apply = accepted=%v state_version=%d, want 2", accepted, next.StateVersion)
	}
	if got, _ := store.LatestAccountStateVersion(ctx, "acc"); got != 2 {
		t.Fatalf("durable latest version after restart = %d, want 2", got)
	}
}

func TestAccountStateMachineForgetDropsAccount(t *testing.T) {
	machine := NewAccountStateMachine()
	_, _ = machine.Apply(context.Background(), AccountEvent{
		AccountID: "acc", Kind: AccountEventHealth, Health: &AccountHealthObservation{Ready: true},
	})
	if _, ok := machine.Snapshot("acc"); !ok {
		t.Fatal("account state missing before Forget")
	}
	machine.Forget("acc")
	if _, ok := machine.Snapshot("acc"); ok {
		t.Fatal("account state survived Forget")
	}
}

func TestManagerRecordRequestResultProjectsCooldownAndRecovery(t *testing.T) {
	manager, account := newQuotaRegressionManager(t)
	ctx := context.Background()

	snap, accepted := manager.RecordRequestResult(ctx, account.ID, AccountRequestResult{
		Kind:     accounts.KindQuota,
		Source:   accounts.CooldownSourceUpstream,
		Message:  "quota exhausted",
		Cooldown: time.Hour,
	})
	if !accepted || snap.Request == nil || snap.Request.Kind != accounts.KindQuota || snap.Request.Success {
		t.Fatalf("request result snapshot = accepted=%v %+v", accepted, snap)
	}
	if !quotaCooled(manager, account.ID) {
		t.Fatal("quota request result did not cool the account in the pool")
	}
	// The pool observer records the authoritative cooldown image back into the
	// state machine.
	cooldownSnap, ok := manager.AccountSnapshot(account.ID)
	if !ok || cooldownSnap.Cooldown == nil || cooldownSnap.Cooldown.UpstreamKind != accounts.KindQuota || cooldownSnap.Cooldown.UpstreamDownUntil.IsZero() {
		t.Fatalf("cooldown facet = %+v", cooldownSnap.Cooldown)
	}

	recovered, accepted := manager.RecordRequestResult(ctx, account.ID, AccountRequestResult{Success: true})
	if !accepted || recovered.Request == nil || !recovered.Request.Success {
		t.Fatalf("success result snapshot = accepted=%v %+v", accepted, recovered)
	}
	if quotaCooled(manager, account.ID) {
		t.Fatal("successful request did not clear the quota cooldown")
	}
	cleared, _ := manager.AccountSnapshot(account.ID)
	if cleared.Cooldown == nil || !cleared.Cooldown.UpstreamDownUntil.IsZero() {
		t.Fatalf("cleared cooldown facet = %+v", cleared.Cooldown)
	}
	if cleared.StateVersion <= cooldownSnap.StateVersion {
		t.Fatalf("state version did not advance: %d -> %d", cooldownSnap.StateVersion, cleared.StateVersion)
	}
}

func TestManagerRecordRequestResultUnknownAccountStillRecords(t *testing.T) {
	manager, _ := newQuotaRegressionManager(t)
	snap, accepted := manager.RecordRequestResult(context.Background(), "missing", AccountRequestResult{
		Kind: executor.KindUnavailable, Cooldown: time.Second,
	})
	if !accepted || snap.Request == nil || snap.Request.Kind != executor.KindUnavailable {
		t.Fatalf("unknown account request result = accepted=%v %+v", accepted, snap)
	}
}
