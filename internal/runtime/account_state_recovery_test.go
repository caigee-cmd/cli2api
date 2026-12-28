package runtime

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

func TestAccountStateMachineOutOfOrderCatalogAndEpochFence(t *testing.T) {
	now := time.Date(2026, 12, 24, 4, 0, 0, 0, time.UTC)
	machine := NewAccountStateMachine()
	machine.SetClock(func() time.Time { return now })
	ctx := context.Background()

	snap, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventCatalog, Version: 2, Epoch: 1,
		Source: AccountEventSourceCatalog,
		Catalog: &AccountCatalogObservation{
			Models: []providers.ModelInfo{{
				PublicModel: "new-model", NativeModel: "new-model",
				Capabilities: providers.ModelCapabilities{ReasoningOptions: []string{"high"}},
			}},
			ClientVersion: "2.0.0", VersionChannel: "qoder",
		},
	})
	if !accepted || snap.Catalog == nil || snap.Catalog.Models[0].PublicModel != "new-model" {
		t.Fatalf("catalog v2 = accepted=%v snapshot=%+v", accepted, snap)
	}
	// Mutating the caller's model capability slice must not mutate the live
	// immutable snapshot.
	if got := snap.Catalog.Models[0].Capabilities.ReasoningOptions[0]; got != "high" {
		t.Fatalf("capability = %q", got)
	}
	stale, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventCatalog, Version: 1, Epoch: 1,
		Source:  AccountEventSourceCatalog,
		Catalog: &AccountCatalogObservation{Models: []providers.ModelInfo{{PublicModel: "old-model"}}},
	})
	if accepted || stale.Catalog.Models[0].PublicModel != "new-model" {
		t.Fatalf("stale catalog accepted=%v snapshot=%+v", accepted, stale)
	}

	_, accepted = machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventWorker, Version: 1, Epoch: 2,
		Source: AccountEventSourceWorker,
		Worker: &AccountWorkerObservation{State: "ready"},
	})
	if !accepted {
		t.Fatal("worker epoch 2 rejected")
	}
	_, accepted = machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventWorker, Version: 99, Epoch: 1,
		Source: AccountEventSourceWorker,
		Worker: &AccountWorkerObservation{State: "dead"},
	})
	if accepted {
		t.Fatal("old worker epoch accepted")
	}
	// An invalid event from a future epoch must not advance the fence.
	_, accepted = machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventQuota, Version: 1, Epoch: 99,
		Source: AccountEventSourceProber,
	})
	if accepted || machine.CurrentEpoch("acc") != 2 {
		t.Fatalf("invalid future-epoch event accepted=%v epoch=%d", accepted, machine.CurrentEpoch("acc"))
	}
	next := machine.BeginObservation("acc", AccountEventCatalog)
	if next <= 2 {
		t.Fatalf("catalog observation version = %d, want > 2", next)
	}
}

func TestAccountStateMachineStatusSyncPreservesClaimTimestamp(t *testing.T) {
	now := time.Date(2026, 12, 24, 4, 30, 0, 0, time.UTC)
	machine := NewAccountStateMachine()
	machine.SetClock(func() time.Time { return now })
	ctx := context.Background()
	claimAt := now.Format(time.RFC3339Nano)
	claimed, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventCheckin, Version: 1, Source: AccountEventSourceCheckin,
		Checkin: &AccountCheckinObservation{
			Status: "success", Message: "claimed", Source: "local", At: now, SyncedAt: now, CheckinAt: claimAt,
		},
	})
	if !accepted || claimed.Checkin == nil || claimed.Checkin.CheckinAt != claimAt || !claimed.Checkin.Contract.CanWriteClaimTime() {
		t.Fatalf("claim = accepted=%v snapshot=%+v", accepted, claimed)
	}
	status, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventCheckinStatus, Version: 1, Source: AccountEventSourceCheckinStatus,
		ObservedAt: now.Add(time.Minute),
		Checkin: &AccountCheckinObservation{
			Status: "already", Message: "upstream already", Source: "upstream", SyncedAt: now.Add(time.Minute),
		},
	})
	if !accepted || status.Checkin == nil || status.Checkin.CheckinAt != claimAt {
		t.Fatalf("status sync erased claim time: accepted=%v checkin=%+v", accepted, status.Checkin)
	}
	if status.Checkin.Contract == nil || status.Checkin.Contract.CanWriteClaimTime() {
		t.Fatalf("status-only contract can write claim time: %+v", status.Checkin.Contract)
	}
}

type failingStateEventStore struct {
	latest   map[string]uint64
	records  []AccountStateEventRecord
	failNext bool
	failRead bool
	reject   bool
}

func (s *failingStateEventStore) AppendAccountStateEvent(_ context.Context, record AccountStateEventRecord) (bool, error) {
	if s.failNext {
		s.failNext = false
		return false, errors.New("injected state event write failure")
	}
	if s.reject {
		return false, nil
	}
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

func (s *failingStateEventStore) LatestAccountStateVersion(_ context.Context, accountID string) (uint64, error) {
	if s.failRead {
		return 0, errors.New("injected state event read failure")
	}
	return s.latest[accountID], nil
}

func TestAccountStateMachineConvergesAfterStateEventWriteFailure(t *testing.T) {
	store := &failingStateEventStore{latest: map[string]uint64{}, failNext: true}
	machine := NewAccountStateMachine()
	machine.SetEventStore(store)
	ctx := context.Background()

	observed := 0
	machine.SetObserver(func(snapshot AccountSnapshot, event AccountEvent) {
		observed++
	})

	// A failed durable append must not commit the candidate or emit it to the
	// pool observer, and must not advance the in-memory version fence.
	failed, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventHealth, Version: 1, Source: AccountEventSourceProbe,
		Health: &AccountHealthObservation{Ready: true, Status: "ready"},
	})
	if accepted || failed.StateVersion != 0 || observed != 0 || len(store.records) != 0 {
		t.Fatalf("failed apply = accepted=%v snapshot=%+v observed=%d records=%+v", accepted, failed, observed, store.records)
	}

	// Once storage recovers, replay the same observation with the same version
	// fence: it is accepted exactly once and converges with the durable ledger.
	first, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventHealth, Version: 1, Source: AccountEventSourceProbe,
		Health: &AccountHealthObservation{Ready: true, Status: "ready"},
	})
	if !accepted || first.StateVersion != 1 || first.Health.Status != "ready" ||
		observed != 1 || len(store.records) != 1 || store.records[0].StateVersion != 1 {
		t.Fatalf("retry apply = accepted=%v snapshot=%+v observed=%d records=%+v", accepted, first, observed, store.records)
	}

	second, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventHealth, Version: 2, Source: AccountEventSourceProbe,
		Health: &AccountHealthObservation{Ready: false, Status: "error", LastError: "down"},
	})
	if !accepted || second.StateVersion != 2 || second.Health.Status != "error" ||
		observed != 2 || len(store.records) != 2 || store.records[1].StateVersion != 2 {
		t.Fatalf("second apply = accepted=%v snapshot=%+v observed=%d records=%+v", accepted, second, observed, store.records)
	}

	// A durable fence rejection must not commit an in-memory observation.
	store.reject = true
	rejected, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventHealth, Version: 3, Source: AccountEventSourceProbe,
		Health: &AccountHealthObservation{Ready: true, Status: "ready"},
	})
	if accepted || rejected.StateVersion != 2 || rejected.Health.Status != "error" || observed != 2 {
		t.Fatalf("durable fence rejection = accepted=%v snapshot=%+v observed=%d", accepted, rejected, observed)
	}
	store.reject = false

	// A later write failure on a newer observation leaves the durable status
	// intact; the next retry advances from version 2 without resurrecting it.
	store.failNext = true
	failedLater, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventHealth, Version: 4, Source: AccountEventSourceProbe,
		Health: &AccountHealthObservation{Ready: true, Status: "ready"},
	})
	if accepted || failedLater.StateVersion != 2 || failedLater.Health.Status != "error" || observed != 2 {
		t.Fatalf("later failed apply = accepted=%v snapshot=%+v observed=%d", accepted, failedLater, observed)
	}
	recovered, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventHealth, Version: 4, Source: AccountEventSourceProbe,
		Health: &AccountHealthObservation{Ready: true, Status: "ready"},
	})
	if !accepted || recovered.StateVersion != 3 || recovered.Health.Status != "ready" ||
		observed != 3 || len(store.records) != 3 || store.records[2].StateVersion != 3 {
		t.Fatalf("later retry apply = accepted=%v snapshot=%+v observed=%d records=%+v", accepted, recovered, observed, store.records)
	}
}

func TestAccountStateMachineFailsClosedOnBaselineLoadError(t *testing.T) {
	store := &failingStateEventStore{latest: map[string]uint64{"acc": 7}, failRead: true}
	machine := NewAccountStateMachine()
	machine.SetEventStore(store)
	ctx := context.Background()

	observed := 0
	machine.SetObserver(func(snapshot AccountSnapshot, event AccountEvent) { observed++ })

	if version := machine.BeginObservation("acc", AccountEventHealth); version != 0 {
		t.Fatalf("baseline error observation version = %d, want 0", version)
	}
	failed, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventHealth, Version: 8, Source: AccountEventSourceProbe,
		Health: &AccountHealthObservation{Ready: true, Status: "ready"},
	})
	if accepted || failed.StateVersion != 0 || observed != 0 || len(store.records) != 0 {
		t.Fatalf("baseline error apply = accepted=%v snapshot=%+v observed=%d", accepted, failed, observed)
	}

	store.failRead = false
	version := machine.BeginObservation("acc", AccountEventHealth)
	if version <= 7 {
		t.Fatalf("recovered observation version = %d, want > 7", version)
	}
	acceptedSnapshot, accepted := machine.Apply(ctx, AccountEvent{
		AccountID: "acc", Kind: AccountEventHealth, Version: version, Source: AccountEventSourceProbe,
		Health: &AccountHealthObservation{Ready: true, Status: "ready"},
	})
	if !accepted || acceptedSnapshot.StateVersion != version || observed != 1 || len(store.records) != 1 {
		t.Fatalf("recovered apply = accepted=%v snapshot=%+v observed=%d records=%+v", accepted, acceptedSnapshot, observed, store.records)
	}
}

func TestManagerAccountStatePersistsAndRestoresThroughSQLite(t *testing.T) {
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "state-recovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{
		Name: "state", Provider: "qoder", Region: "cn", Enabled: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(ManagerConfig{DataDir: t.TempDir()}, store, nil)
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 24, 5, 0, 0, 0, time.UTC)
	manager.AccountState().SetClock(func() time.Time { return now })

	quotaVersion := manager.nextAccountObservation(account.ID, AccountEventQuota)
	if snap, ok := manager.AccountState().Apply(ctx, AccountEvent{
		AccountID: account.ID, Kind: AccountEventQuota, Version: quotaVersion, Epoch: 1,
		Source: AccountEventSourceProber,
		Quota:  &AccountQuotaObservation{Snapshot: smTestQuota(100, 60, now.Format(time.RFC3339)), Published: true},
	}); !ok || snap.Quota == nil {
		t.Fatalf("quota apply = ok=%v snapshot=%+v", ok, snap)
	}
	healthVersion := manager.nextAccountObservation(account.ID, AccountEventHealth)
	if _, ok := manager.AccountState().Apply(ctx, AccountEvent{
		AccountID: account.ID, Kind: AccountEventHealth, Version: healthVersion, Epoch: 1,
		Source: AccountEventSourceProbe,
		Health: &AccountHealthObservation{Ready: true, Hot: true, Status: "ready", UID: "uid-1"},
	}); !ok {
		t.Fatal("health apply rejected")
	}
	catalogVersion := manager.nextAccountObservation(account.ID, AccountEventCatalog)
	if _, ok := manager.AccountState().Apply(ctx, AccountEvent{
		AccountID: account.ID, Kind: AccountEventCatalog, Version: catalogVersion, Epoch: 1,
		Source: AccountEventSourceCatalog,
		Catalog: &AccountCatalogObservation{
			Models:        []providers.ModelInfo{{PublicModel: "m1", NativeModel: "m1"}},
			ClientVersion: "1.0.0", VersionChannel: "qoder",
		},
	}); !ok {
		t.Fatal("catalog apply rejected")
	}
	checkinVersion := manager.nextAccountObservation(account.ID, AccountEventCheckinStatus)
	if _, ok := manager.AccountState().Apply(ctx, AccountEvent{
		AccountID: account.ID, Kind: AccountEventCheckinStatus, Version: checkinVersion, Epoch: 1,
		Source:  AccountEventSourceCheckinStatus,
		Checkin: &AccountCheckinObservation{Status: "already", Message: "upstream", Source: "upstream", SyncedAt: now},
	}); !ok {
		t.Fatal("checkin status apply rejected")
	}
	if _, ok := manager.AccountState().Apply(ctx, AccountEvent{
		AccountID: account.ID, Kind: AccountEventWorker, Version: 1, Epoch: 2,
		Source: AccountEventSourceWorker,
		Worker: &AccountWorkerObservation{Runtime: "in_process", State: "ready", Restarts: 1},
	}); !ok {
		t.Fatal("worker apply rejected")
	}
	if _, ok := manager.AccountState().Apply(ctx, AccountEvent{
		AccountID: account.ID, Kind: AccountEventCooldown, Version: 10, Epoch: 2,
		Source: AccountEventSourcePool,
		Cooldown: &AccountCooldownObservation{
			UpstreamDownUntil: now.Add(time.Hour), UpstreamKind: accounts.KindQuota,
			LastKind: accounts.KindQuota, QuotaCooldownGeneration: 4,
		},
	}); !ok {
		t.Fatal("cooldown apply rejected")
	}
	requestSnap, ok := manager.RecordRequestResult(ctx, account.ID, AccountRequestResult{
		Model: "m1", Kind: accounts.KindQuota, Cooldown: time.Hour, Message: "quota", Success: false,
	})
	if !ok || requestSnap.Request == nil {
		t.Fatalf("request result = ok=%v snapshot=%+v", ok, requestSnap)
	}
	before, ok := manager.AccountSnapshot(account.ID)
	if !ok || before.StateVersion == 0 || before.Epoch != 2 || before.Quota == nil || before.Health == nil ||
		before.Catalog == nil || before.Checkin == nil || before.Worker == nil || before.Cooldown == nil ||
		before.Request == nil {
		t.Fatalf("pre-restart snapshot = ok=%v %+v", ok, before)
	}
	if got, _ := store.LatestStateVersion(ctx, "account", account.ID); got == 0 {
		t.Fatal("real SQLite state-event sink was not wired")
	}
	_ = manager.Close()

	restarted := NewManager(ManagerConfig{DataDir: t.TempDir()}, store, nil)
	if err := restarted.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	after, ok := restarted.AccountSnapshot(account.ID)
	if !ok {
		t.Fatal("restarted account snapshot missing")
	}
	if after.StateVersion < before.StateVersion || after.Epoch != 2 || after.Quota == nil || after.Health == nil ||
		after.Catalog == nil || after.Checkin == nil || after.Worker == nil || after.Request == nil {
		t.Fatalf("restored snapshot = %+v (before=%+v)", after, before)
	}
	nextEpoch := restarted.nextStartEpoch(account.ID)
	if nextEpoch <= after.Epoch {
		t.Fatalf("next start epoch = %d, want > restored epoch %d", nextEpoch, after.Epoch)
	}
	if _, accepted := restarted.AccountState().Apply(ctx, AccountEvent{
		AccountID: account.ID, Kind: AccountEventWorker, Epoch: nextEpoch, Source: AccountEventSourceWorker,
		Worker: &AccountWorkerObservation{State: "starting"},
	}); !accepted {
		t.Fatalf("worker event at restored next epoch %d was rejected", nextEpoch)
	}
	if next := restarted.nextAccountObservation(account.ID, AccountEventQuota); next <= quotaVersion {
		t.Fatalf("next quota observation = %d, want > %d", next, quotaVersion)
	}
}

func TestManagerRestoresCooldownRowsAndGenerationIntoStateMachine(t *testing.T) {
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "cooldown-recovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{
		Name: "cool", Provider: "qoder", Region: "cn", Enabled: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(ManagerConfig{DataDir: t.TempDir()}, store, nil)
	manager.Pool().Upsert(Item{ID: account.ID, Provider: "qoder", Region: "cn", Runtime: string(providers.RuntimeInProcess)})
	manager.Pool().MarkClassified(account.ID, Classified{
		Kind: accounts.KindQuota, Cooldown: time.Hour, Message: "quota exhausted",
	})
	manager.Flush()
	manager.Close()

	restarted := NewManager(ManagerConfig{DataDir: t.TempDir()}, store, nil)
	if err := restarted.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	restarted.Pool().Upsert(Item{ID: account.ID, Provider: "qoder", Region: "cn", Runtime: string(providers.RuntimeInProcess)})
	restarted.TestRestoreCooldowns(ctx)

	item, ok := restarted.Pool().ByID(account.ID)
	if !ok || !item.UpstreamDownUntil.After(time.Now()) || item.UpstreamKind != accounts.KindQuota {
		t.Fatalf("restored pool item = ok=%v %+v", ok, item)
	}
	if item.QuotaCooldownGeneration == 0 {
		t.Fatal("cooldown generation was not restored from durable state")
	}
	snap, ok := restarted.AccountSnapshot(account.ID)
	if !ok || snap.Cooldown == nil || snap.Cooldown.UpstreamKind != accounts.KindQuota ||
		snap.Cooldown.UpstreamDownUntil.IsZero() {
		t.Fatalf("restored state cooldown = ok=%v %+v", ok, snap.Cooldown)
	}
}

func TestManagerRestoreDoesNotResurrectClearedCooldownFromStaleSnapshot(t *testing.T) {
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "cooldown-clear-recovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{
		Name: "clear", Provider: "qoder", Region: "cn", Enabled: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(ManagerConfig{DataDir: t.TempDir()}, store, nil)
	manager.Pool().Upsert(Item{ID: account.ID, Provider: "qoder", Region: "cn", Runtime: string(providers.RuntimeInProcess)})
	manager.Pool().MarkClassified(account.ID, Classified{
		Kind: accounts.KindQuota, Cooldown: time.Hour, Message: "quota exhausted",
	})
	manager.Flush()
	if err := manager.ClearCooldown(ctx, account.ID, ""); err != nil {
		t.Fatal(err)
	}
	manager.Flush()
	manager.Close()

	restarted := NewManager(ManagerConfig{DataDir: t.TempDir()}, store, nil)
	if err := restarted.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	restarted.Pool().Upsert(Item{ID: account.ID, Provider: "qoder", Region: "cn", Runtime: string(providers.RuntimeInProcess)})
	restarted.TestRestoreCooldowns(ctx)
	item, _ := restarted.Pool().ByID(account.ID)
	if !item.UpstreamDownUntil.IsZero() || !item.DownUntil.IsZero() {
		t.Fatalf("cleared cooldown resurrected in pool: %+v", item)
	}
	snap, _ := restarted.AccountSnapshot(account.ID)
	if snap.Cooldown != nil {
		t.Fatalf("cleared cooldown resurrected in state: %+v", snap.Cooldown)
	}
}

func TestManagerPoolObserverRecordsExecutorOutcomesAndFencesOrder(t *testing.T) {
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "pool-observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{
		Name: "observer", Provider: "qoder", Region: "cn", Enabled: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(ManagerConfig{DataDir: t.TempDir()}, store, nil)
	defer manager.Close()
	manager.Pool().Upsert(Item{ID: account.ID, Provider: "qoder", Region: "cn", Runtime: string(providers.RuntimeInProcess)})

	manager.Pool().MarkClassified(account.ID, Classified{
		Kind: accounts.KindRateLimit, Model: "m1", Cooldown: time.Hour, Message: "429",
	})
	snap, ok := manager.AccountSnapshot(account.ID)
	if !ok || snap.Request == nil || snap.Request.Success || snap.Request.Kind != accounts.KindRateLimit || snap.Request.Model != "m1" {
		t.Fatalf("executor failure request facet = ok=%v %+v", ok, snap.Request)
	}
	if snap.Request.Cooldown < 59*time.Minute || snap.Request.Cooldown > time.Hour {
		t.Fatalf("executor failure cooldown = %s, want ~1h", snap.Request.Cooldown)
	}
	if snap.Cooldown == nil || snap.Cooldown.ModelLastKind["m1"] != accounts.KindRateLimit {
		t.Fatalf("executor failure cooldown facet = %+v", snap.Cooldown)
	}

	manager.Pool().MarkOK(account.ID, "m1")
	snap, _ = manager.AccountSnapshot(account.ID)
	if snap.Request == nil || !snap.Request.Success || snap.Request.Model != "m1" {
		t.Fatalf("executor success request facet = %+v", snap.Request)
	}

	// Simulate two observer deliveries arriving out of production order. The
	// manager-level pool version fence must drop the older one.
	manager.observePoolState(Item{
		ID: account.ID, StateVersion: 20, UpstreamDownUntil: time.Now().Add(time.Hour),
		UpstreamKind: accounts.KindQuota, LastError: "new",
	})
	manager.observePoolState(Item{
		ID: account.ID, StateVersion: 19, UpstreamDownUntil: time.Now().Add(time.Minute),
		UpstreamKind: accounts.KindRateLimit, LastError: "old",
	})
	snap, _ = manager.AccountSnapshot(account.ID)
	if snap.Cooldown == nil || snap.Cooldown.UpstreamKind != accounts.KindQuota || snap.Cooldown.LastError != "new" {
		t.Fatalf("stale pool observer overwrote newer cooldown: %+v", snap.Cooldown)
	}
}

type blockingStateEventStore struct {
	accountID string
	entered   chan struct{}
	release   chan struct{}
	once      sync.Once
}

func (s *blockingStateEventStore) AppendAccountStateEvent(_ context.Context, record AccountStateEventRecord) (bool, error) {
	if record.AccountID == s.accountID {
		s.once.Do(func() { close(s.entered) })
		<-s.release
	}
	return true, nil
}

func (s *blockingStateEventStore) LatestAccountStateVersion(context.Context, string) (uint64, error) {
	return 0, nil
}

func TestAccountStateMachineEventStoreDoesNotBlockOtherAccounts(t *testing.T) {
	store := &blockingStateEventStore{
		accountID: "a", entered: make(chan struct{}), release: make(chan struct{}),
	}
	machine := NewAccountStateMachine()
	machine.SetEventStore(store)
	doneA := make(chan bool, 1)
	go func() {
		_, ok := machine.Apply(context.Background(), AccountEvent{
			AccountID: "a", Kind: AccountEventHealth, Source: AccountEventSourceProbe,
			Health: &AccountHealthObservation{Ready: true},
		})
		doneA <- ok
	}()
	select {
	case <-store.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("account a did not reach state-event append")
	}
	doneB := make(chan bool, 1)
	go func() {
		_, ok := machine.Apply(context.Background(), AccountEvent{
			AccountID: "b", Kind: AccountEventHealth, Source: AccountEventSourceProbe,
			Health: &AccountHealthObservation{Ready: true},
		})
		doneB <- ok
	}()
	select {
	case ok := <-doneB:
		if !ok {
			t.Fatal("account b apply was rejected")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("account b was blocked by account a's state-event write")
	}
	close(store.release)
	select {
	case ok := <-doneA:
		if !ok {
			t.Fatal("account a apply was rejected")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("account a did not finish after release")
	}
}

type blockingCheckinStore struct {
	*sqlstore.Store
	providerEntered chan struct{}
	providerRelease chan struct{}
	storeEntered    chan struct{}
	storeRelease    chan struct{}
	providerOnce    sync.Once
	storeOnce       sync.Once
}

func (s *blockingCheckinStore) RecordCheckin(ctx context.Context, id, status, msg string, at time.Time) error {
	s.storeOnce.Do(func() { close(s.storeEntered) })
	<-s.storeRelease
	return s.Store.RecordCheckin(ctx, id, status, msg, at)
}

func (s *blockingCheckinStore) RecordCheckinWithContract(ctx context.Context, id string, record accounts.CheckinContractRecord) error {
	s.storeOnce.Do(func() { close(s.storeEntered) })
	<-s.storeRelease
	return s.Store.RecordCheckinWithContract(ctx, id, record)
}

type blockingCheckinFunc func(context.Context, string) (providers.CheckinResult, error)

func (f blockingCheckinFunc) Checkin(ctx context.Context, accountID string) (providers.CheckinResult, error) {
	return f(ctx, accountID)
}

func TestManagerDoesNotHoldGlobalLockDuringProviderOrSQLite(t *testing.T) {
	ctx := context.Background()
	base, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "lock-check.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	store := &blockingCheckinStore{
		Store: base, providerEntered: make(chan struct{}), providerRelease: make(chan struct{}),
		storeEntered: make(chan struct{}), storeRelease: make(chan struct{}),
	}
	account, err := base.Create(ctx, accounts.CreateAccount{Name: "check", Provider: "qoder", Region: "cn", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{
		ID: "qoder",
		Checkin: blockingCheckinFunc(func(context.Context, string) (providers.CheckinResult, error) {
			store.providerOnce.Do(func() { close(store.providerEntered) })
			<-store.providerRelease
			return providers.CheckinResult{Status: "success", Message: "claimed"}, nil
		}),
	})
	manager := NewManager(ManagerConfig{DataDir: t.TempDir()}, store, nil)
	manager.SetProviders(registry)
	defer manager.Close()

	done := make(chan error, 1)
	go func() {
		_, err := manager.CheckinAccount(ctx, account.ID)
		done <- err
	}()
	select {
	case <-store.providerEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("provider check-in did not start")
	}
	if !manager.mu.TryLock() {
		t.Fatal("Manager.mu held across provider network call")
	}
	manager.mu.Unlock()
	close(store.providerRelease)

	select {
	case <-store.storeEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("check-in did not reach SQLite commit")
	}
	if !manager.mu.TryLock() {
		t.Fatal("Manager.mu held across SQLite check-in commit")
	}
	manager.mu.Unlock()
	close(store.storeRelease)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("check-in failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("check-in did not finish")
	}
}
