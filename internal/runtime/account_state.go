package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// AccountEventKind names the account facet an AccountEvent updates. Every
// facet flows through the same per-account AccountStateMachine so state
// changes are serialized, versioned, and attributable to one source.
type AccountEventKind string

const (
	// AccountEventQuota publishes a canonical quota snapshot.
	AccountEventQuota AccountEventKind = "quota"
	// AccountEventCheckin records a real check-in claim result.
	AccountEventCheckin AccountEventKind = "checkin"
	// AccountEventCheckinStatus records a read-only upstream status sync.
	AccountEventCheckinStatus AccountEventKind = "checkin_status"
	// AccountEventCooldown records the pool's authoritative cooldown image.
	AccountEventCooldown AccountEventKind = "cooldown"
	// AccountEventHealth records a probe-derived health observation.
	AccountEventHealth AccountEventKind = "health"
	// AccountEventCatalog publishes a model catalog snapshot.
	AccountEventCatalog AccountEventKind = "catalog"
	// AccountEventWorker records child-process/in-process worker lifecycle.
	AccountEventWorker AccountEventKind = "worker"
	// AccountEventRequest records one request outcome (success or classified
	// failure).
	AccountEventRequest AccountEventKind = "request"
)

// AccountEvent sources identify who produced an observation. They are carried
// onto every resulting AccountSnapshot so state changes stay auditable.
const (
	AccountEventSourceUnknown       = "unknown"
	AccountEventSourceStore         = "store"
	AccountEventSourceProber        = "prober"
	AccountEventSourceWorker        = "worker"
	AccountEventSourceForced        = "forced"
	AccountEventSourceQuota         = "quota"
	AccountEventSourceProbe         = "probe"
	AccountEventSourceCatalog       = "catalog"
	AccountEventSourceCheckin       = "checkin"
	AccountEventSourceCheckinStatus = "checkin_status"
	AccountEventSourcePool          = "pool"
	AccountEventSourceRequest       = "request"
	AccountEventSourceOperator      = "operator"
)

// AccountEvent is one input to an account's state machine. Callers perform any
// network I/O before building the event; Apply only reduces the observation in
// a short per-account critical section.
type AccountEvent struct {
	AccountID string
	Kind      AccountEventKind
	// Version is the caller's monotonic observation/generation number for this
	// facet. A version lower than the last accepted version for the same facet
	// is stale and dropped; an equal version is accepted only when ObservedAt
	// is strictly newer (fresher observation of the same generation). Zero is
	// unversioned.
	Version uint64
	// Epoch fences events from a previous worker/run generation. A lower epoch
	// than the account's current epoch is dropped. A higher epoch advances the
	// fence and resets per-facet version fences. Zero inherits the current
	// epoch.
	Epoch uint64
	// ObservedAt is when the upstream fact was observed. Zero uses the state
	// machine clock at Apply time.
	ObservedAt time.Time
	// Source identifies the producer (see AccountEventSource* constants).
	Source string

	Quota    *AccountQuotaObservation
	Checkin  *AccountCheckinObservation
	Health   *AccountHealthObservation
	Catalog  *AccountCatalogObservation
	Worker   *AccountWorkerObservation
	Cooldown *AccountCooldownObservation
	Request  *AccountRequestObservation
}

// AccountQuotaObservation carries one validated quota sample.
type AccountQuotaObservation struct {
	// Snapshot is the canonical persisted quota image.
	Snapshot *accounts.QuotaSnapshot
	// Info is the raw provider quota fact used for cooldown recovery, when the
	// source has one (in-process prober).
	Info *providers.QuotaInfo
	// Published distinguishes a persisted sample from a read-only probe.
	// Read-only probes never change state.
	Published bool
	// CooldownGeneration fences cooldown recovery against newer quota failures.
	CooldownGeneration uint64
}

// AccountCheckinObservation carries one claim result or status observation.
type AccountCheckinObservation struct {
	Status        string
	Message       string
	Source        string
	At            time.Time
	SyncedAt      time.Time
	CheckinAt     string
	AutoTime      string
	RewardCredits float64
	Streak        int
	// Contract carries the provider-neutral claim evidence when available.
	Contract *providers.CheckinContract
}

// AccountHealthObservation carries one probe-derived health observation.
type AccountHealthObservation struct {
	Ready     bool
	Hot       bool
	InFlight  int
	Restarts  int
	LastError string
	Status    string
	Kind      string
	UID       string
}

// AccountCatalogObservation carries one model catalog snapshot.
type AccountCatalogObservation struct {
	Models         []providers.ModelInfo
	ClientVersion  string
	VersionChannel string
}

// AccountWorkerObservation carries one worker/process lifecycle observation.
type AccountWorkerObservation struct {
	Runtime       string
	URL           string
	State         string
	Restarts      int
	NextRestartAt time.Time
	BackoffLevel  int
	LastError     string
}

// AccountCooldownObservation is the immutable cooldown image published by the
// routing pool. Cooldown math stays in executor; runtime only records it.
type AccountCooldownObservation struct {
	DownUntil               time.Time
	UpstreamDownUntil       time.Time
	GatewayDownUntil        time.Time
	UpstreamKind            string
	GatewayKind             string
	LastError               string
	LastKind                string
	BackoffLevel            int
	ModelDownUntil          map[string]time.Time
	ModelUpstreamDownUntil  map[string]time.Time
	ModelGatewayDownUntil   map[string]time.Time
	ModelBackoff            map[string]int
	ModelLastKind           map[string]string
	QuotaCooldownGeneration uint64
}

// AccountRequestObservation is one request outcome for an account. It is
// projected into the routing pool (MarkOK / MarkClassified) when applied via
// Manager.RecordRequestResult.
type AccountRequestObservation struct {
	Model      string
	Kind       string
	Source     string
	Message    string
	Cooldown   time.Duration
	Hard       bool
	Status     int
	Code       string
	Type       string
	RetryAfter time.Duration
	Success    bool
}

// AccountRequestResult is the public request-outcome payload accepted by
// Manager.RecordRequestResult.
type AccountRequestResult = AccountRequestObservation

// AccountQuotaState is the immutable quota facet of an AccountSnapshot.
type AccountQuotaState struct {
	Snapshot           *accounts.QuotaSnapshot `json:"snapshot,omitempty"`
	Info               *providers.QuotaInfo    `json:"info,omitempty"`
	Fact               *providers.QuotaFact    `json:"fact,omitempty"`
	CooldownGeneration uint64                  `json:"cooldown_generation,omitempty"`
	Published          bool                    `json:"published,omitempty"`
}

// AccountCheckinState is the immutable check-in facet of an AccountSnapshot.
type AccountCheckinState struct {
	Status        string                     `json:"status,omitempty"`
	Message       string                     `json:"message,omitempty"`
	Source        string                     `json:"source,omitempty"`
	At            time.Time                  `json:"at,omitempty"`
	SyncedAt      time.Time                  `json:"synced_at,omitempty"`
	CheckinAt     string                     `json:"checkin_at,omitempty"`
	AutoTime      string                     `json:"auto_time,omitempty"`
	RewardCredits float64                    `json:"reward_credits,omitempty"`
	Streak        int                        `json:"streak,omitempty"`
	Contract      *providers.CheckinContract `json:"contract,omitempty"`
}

// AccountHealthState is the immutable health facet of an AccountSnapshot.
type AccountHealthState struct {
	Ready     bool   `json:"ready"`
	Hot       bool   `json:"hot"`
	InFlight  int    `json:"in_flight,omitempty"`
	Restarts  int    `json:"restarts,omitempty"`
	LastError string `json:"last_error,omitempty"`
	Status    string `json:"status,omitempty"`
	Kind      string `json:"kind,omitempty"`
	UID       string `json:"uid,omitempty"`
}

// AccountCatalogState is the immutable catalog facet of an AccountSnapshot.
type AccountCatalogState struct {
	Models         []providers.ModelInfo `json:"models,omitempty"`
	ClientVersion  string                `json:"client_version,omitempty"`
	VersionChannel string                `json:"version_channel,omitempty"`
}

// AccountWorkerState is the immutable worker lifecycle facet of an
// AccountSnapshot.
type AccountWorkerState struct {
	Runtime       string    `json:"runtime,omitempty"`
	URL           string    `json:"url,omitempty"`
	State         string    `json:"state,omitempty"`
	Restarts      int       `json:"restarts,omitempty"`
	NextRestartAt time.Time `json:"next_restart_at,omitempty"`
	BackoffLevel  int       `json:"backoff_level,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
}

// AccountCooldownState is the immutable cooldown facet of an AccountSnapshot.
type AccountCooldownState struct {
	DownUntil               time.Time            `json:"down_until,omitempty"`
	UpstreamDownUntil       time.Time            `json:"upstream_down_until,omitempty"`
	GatewayDownUntil        time.Time            `json:"gateway_down_until,omitempty"`
	UpstreamKind            string               `json:"upstream_kind,omitempty"`
	GatewayKind             string               `json:"gateway_kind,omitempty"`
	LastError               string               `json:"last_error,omitempty"`
	LastKind                string               `json:"last_kind,omitempty"`
	BackoffLevel            int                  `json:"backoff_level,omitempty"`
	ModelDownUntil          map[string]time.Time `json:"model_down_until,omitempty"`
	ModelUpstreamDownUntil  map[string]time.Time `json:"model_upstream_down_until,omitempty"`
	ModelGatewayDownUntil   map[string]time.Time `json:"model_gateway_down_until,omitempty"`
	ModelBackoff            map[string]int       `json:"model_backoff,omitempty"`
	ModelLastKind           map[string]string    `json:"model_last_kind,omitempty"`
	QuotaCooldownGeneration uint64               `json:"quota_cooldown_generation,omitempty"`
}

// AccountRequestState is the immutable request-result facet of an
// AccountSnapshot.
type AccountRequestState struct {
	Model      string        `json:"model,omitempty"`
	Kind       string        `json:"kind,omitempty"`
	Source     string        `json:"source,omitempty"`
	Message    string        `json:"message,omitempty"`
	Cooldown   time.Duration `json:"cooldown,omitempty"`
	Hard       bool          `json:"hard,omitempty"`
	Status     int           `json:"status,omitempty"`
	Code       string        `json:"code,omitempty"`
	Type       string        `json:"type,omitempty"`
	RetryAfter time.Duration `json:"retry_after,omitempty"`
	Success    bool          `json:"success"`
}

// AccountSnapshot is the immutable projection of one account's state at a
// point in time. Every accepted AccountEvent bumps StateVersion and stamps
// ObservedAt, Source and Epoch. Snapshot()/Apply() return deep clones; the
// observer receives a deep clone too, so callers can never mutate live state.
type AccountSnapshot struct {
	AccountID    string    `json:"account_id"`
	StateVersion uint64    `json:"state_version"`
	ObservedAt   time.Time `json:"observed_at,omitempty"`
	Source       string    `json:"source,omitempty"`
	Epoch        uint64    `json:"epoch,omitempty"`

	// FacetVersions/FacetObservedAt preserve the per-facet out-of-order
	// fences across a restart. They are populated from AccountEvent.Version
	// and ObservedAt for versioned observations.
	FacetVersions   map[string]uint64    `json:"facet_versions,omitempty"`
	FacetObservedAt map[string]time.Time `json:"facet_observed_at,omitempty"`

	Quota    *AccountQuotaState    `json:"quota,omitempty"`
	Checkin  *AccountCheckinState  `json:"checkin,omitempty"`
	Health   *AccountHealthState   `json:"health,omitempty"`
	Catalog  *AccountCatalogState  `json:"catalog,omitempty"`
	Worker   *AccountWorkerState   `json:"worker,omitempty"`
	Cooldown *AccountCooldownState `json:"cooldown,omitempty"`
	Request  *AccountRequestState  `json:"request,omitempty"`
}

// AccountStateObserver is invoked after an event is accepted, serialized per
// account and outside every state-machine lock. The snapshot is a deep clone.
// Observers must not synchronously Apply another event for the same account.
type AccountStateObserver func(snapshot AccountSnapshot, event AccountEvent)

// AccountStateEventRecord is the durable projection of one accepted account
// event. Its fields mirror the SQLite state_events ledger (internal/store owns
// the table); runtime stays free of store types so the assembly can adapt it
// with a tiny bridge.
type AccountStateEventRecord struct {
	Scope        string
	EntityID     string
	AccountID    string
	StateVersion uint64
	ObservedAt   time.Time
	Source       string
	Epoch        uint64
	EventType    string
	Payload      []byte
}

// AccountStateEventStore is the optional persistence seam for account state
// versions. Implementations must ignore a stale StateVersion (store wins) and
// be safe for concurrent use. When a Manager's store does not implement this,
// the state machine stays in memory while facts still persist through the
// existing AccountStore methods.
type AccountStateEventStore interface {
	AppendAccountStateEvent(ctx context.Context, record AccountStateEventRecord) (bool, error)
	LatestAccountStateVersion(ctx context.Context, accountID string) (uint64, error)
}

// AccountStateEventLoader is the optional read side of a durable account
// state ledger. When implemented, the machine restores the latest full
// snapshot (including facet generation fences) instead of only raising its
// global StateVersion floor. Keeping this separate preserves compatibility
// with small append-only test sinks.
type AccountStateEventLoader interface {
	LatestAccountStateEvent(ctx context.Context, accountID string) (AccountStateEventRecord, bool, error)
}

// AccountStateEventStoreFuncs adapts two plain callbacks (for example a thin
// bridge to internal/store.StateEventStore) into an AccountStateEventStore.
type AccountStateEventStoreFuncs struct {
	Append func(ctx context.Context, record AccountStateEventRecord) (bool, error)
	Latest func(ctx context.Context, accountID string) (uint64, error)
}

func (f AccountStateEventStoreFuncs) AppendAccountStateEvent(ctx context.Context, record AccountStateEventRecord) (bool, error) {
	if f.Append == nil {
		return false, nil
	}
	return f.Append(ctx, record)
}

func (f AccountStateEventStoreFuncs) LatestAccountStateVersion(ctx context.Context, accountID string) (uint64, error) {
	if f.Latest == nil {
		return 0, nil
	}
	return f.Latest(ctx, accountID)
}

// AccountStateMachine serializes account events per account. The account map
// lock is held only to look up or create a per-account state; reduction,
// persistence and observer dispatch happen under the account's own short
// locks, so no global Manager lock is ever held across store/provider/worker
// calls.
type AccountStateMachine struct {
	mu         sync.Mutex
	accounts   map[string]*accountState
	now        func() time.Time
	observer   AccountStateObserver
	eventStore AccountStateEventStore
}

type accountState struct {
	accountID string

	// applyMu serializes Apply (reduce -> persist -> observe) per account so
	// observers see snapshots in StateVersion order.
	applyMu sync.Mutex

	// mu guards the snapshot and fences below.
	mu            sync.Mutex
	snapshot      AccountSnapshot
	hasState      bool
	versionLoaded bool
	epoch         uint64
	versions      map[AccountEventKind]uint64
	observedAt    map[AccountEventKind]time.Time
	nextVersion   map[AccountEventKind]uint64
	// baselineErr records a failed durable baseline load. Until a retry succeeds,
	// Apply must fail closed instead of committing in-memory state below the
	// persisted version fence.
	baselineErr error
}

// NewAccountStateMachine returns an empty, ready-to-use state machine.
func NewAccountStateMachine() *AccountStateMachine {
	return &AccountStateMachine{
		accounts: map[string]*accountState{},
		now:      time.Now,
	}
}

// SetClock overrides the clock used to stamp zero ObservedAt values. Tests use
// it as a virtual clock; passing nil restores time.Now.
func (m *AccountStateMachine) SetClock(now func() time.Time) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if now == nil {
		now = time.Now
	}
	m.now = now
	m.mu.Unlock()
}

// SetObserver installs the snapshot observer. Passing nil clears it.
func (m *AccountStateMachine) SetObserver(observer AccountStateObserver) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.observer = observer
	m.mu.Unlock()
}

// SetEventStore installs the optional durable state-event seam.
func (m *AccountStateMachine) SetEventStore(store AccountStateEventStore) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.eventStore = store
	m.mu.Unlock()
}

// EventStore returns the installed durable state-event seam, if any.
func (m *AccountStateMachine) EventStore() AccountStateEventStore {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.eventStore
}

func (m *AccountStateMachine) stateFor(accountID string) *accountState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.accounts == nil {
		m.accounts = map[string]*accountState{}
	}
	st := m.accounts[accountID]
	if st == nil {
		st = &accountState{
			accountID:   accountID,
			snapshot:    AccountSnapshot{AccountID: accountID},
			versions:    map[AccountEventKind]uint64{},
			observedAt:  map[AccountEventKind]time.Time{},
			nextVersion: map[AccountEventKind]uint64{},
		}
		m.accounts[accountID] = st
	}
	return st
}

// BeginObservation reserves the next monotonic observation version for one
// account facet. Callers capture the version before network I/O and pass it as
// AccountEvent.Version so a slow older observation cannot overwrite a newer
// one. A durable baseline is loaded first so a restart never reserves a version
// below the persisted facet fence.
func (m *AccountStateMachine) BeginObservation(accountID string, kind AccountEventKind) uint64 {
	return m.beginObservation(context.Background(), accountID, kind)
}

func (m *AccountStateMachine) beginObservation(ctx context.Context, accountID string, kind AccountEventKind) uint64 {
	if m == nil {
		return 0
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	st := m.stateFor(accountID)
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	m.ensureBaselineLocked(ctx, st)
	st.mu.Lock()
	baselineErr := st.baselineErr
	st.mu.Unlock()
	if baselineErr != nil {
		return 0
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	if st.nextVersion == nil {
		st.nextVersion = map[AccountEventKind]uint64{}
	}
	floor := st.nextVersion[kind]
	if st.versions[kind] > floor {
		floor = st.versions[kind]
	}
	if st.snapshot.StateVersion > floor {
		floor = st.snapshot.StateVersion
	}
	floor++
	st.nextVersion[kind] = floor
	return floor
}

// Apply reduces one account event. It returns the resulting immutable snapshot
// and whether the event was accepted; stale versions/epochs and read-only
// probes return (current snapshot, false). Reduction happens on a candidate
// copy and is committed only after the durable fence accepts it.
func (m *AccountStateMachine) Apply(ctx context.Context, event AccountEvent) (AccountSnapshot, bool) {
	if m == nil {
		return AccountSnapshot{}, false
	}
	event.AccountID = strings.TrimSpace(event.AccountID)
	if event.AccountID == "" {
		return AccountSnapshot{}, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	st := m.stateFor(event.AccountID)
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	m.ensureBaselineLocked(ctx, st)
	st.mu.Lock()
	baselineErr := st.baselineErr
	st.mu.Unlock()
	if baselineErr != nil {
		st.mu.Lock()
		current := cloneAccountSnapshot(st.snapshot)
		st.mu.Unlock()
		return current, false
	}

	m.mu.Lock()
	nowFn := m.now
	sink := m.eventStore
	observer := m.observer
	m.mu.Unlock()
	if nowFn == nil {
		nowFn = time.Now
	}
	observedAt := event.ObservedAt
	if observedAt.IsZero() {
		observedAt = nowFn()
	}

	st.mu.Lock()
	current := cloneAccountSnapshot(st.snapshot)
	candidate := cloneAccountStateForReduce(st)
	st.mu.Unlock()

	snapshot, accepted := reduceAccountEvent(candidate, event, observedAt)
	if !accepted {
		return current, false
	}

	if sink != nil && shouldPersistAccountEvent(event) {
		applied, err := persistAccountStateEvent(ctx, sink, event, snapshot)
		if err != nil {
			// Fail closed: never commit or emit a candidate whose durable
			// version fence was not accepted. Stale in-memory state stays
			// readable until a later Apply re-reads the baseline and retries.
			st.mu.Lock()
			st.versionLoaded = false
			st.baselineErr = err
			st.mu.Unlock()
			return current, false
		}
		if !applied {
			// The durable ledger is authoritative for StateVersion. Drop the
			// candidate and reload the baseline before the next observation.
			st.mu.Lock()
			st.versionLoaded = false
			st.baselineErr = nil
			st.mu.Unlock()
			return current, false
		}
	}

	st.mu.Lock()
	st.snapshot = snapshot
	st.hasState = candidate.hasState
	st.epoch = candidate.epoch
	st.versions = candidate.versions
	st.observedAt = candidate.observedAt
	st.baselineErr = nil
	st.mu.Unlock()

	if observer != nil {
		observer(cloneAccountSnapshot(snapshot), event)
	}
	return cloneAccountSnapshot(snapshot), true
}

func shouldPersistAccountEvent(event AccountEvent) bool {
	// Pool-origin cooldown images are already durable in cooldown rows. Avoid
	// double-writing every cooldown transition into the state-event ledger.
	return !(event.Kind == AccountEventCooldown && event.Source == AccountEventSourcePool)
}

func cloneAccountStateForReduce(st *accountState) *accountState {
	candidate := &accountState{
		accountID:   st.accountID,
		snapshot:    cloneAccountSnapshot(st.snapshot),
		hasState:    st.hasState,
		epoch:       st.epoch,
		versions:    cloneEventKindVersions(st.versions),
		observedAt:  cloneEventKindTimes(st.observedAt),
		nextVersion: st.nextVersion,
	}
	return candidate
}

// ensureBaselineLocked lazily loads the durable snapshot/version once per
// account. Callers hold st.applyMu, so concurrent observations for one account
// cannot race the baseline read or reserve versions from the old process.
func (m *AccountStateMachine) ensureBaselineLocked(ctx context.Context, st *accountState) {
	if st == nil {
		return
	}
	m.mu.Lock()
	sink := m.eventStore
	m.mu.Unlock()
	st.mu.Lock()
	loaded := st.versionLoaded
	st.mu.Unlock()
	if loaded {
		return
	}
	if sink == nil {
		st.mu.Lock()
		st.versionLoaded = true
		st.baselineErr = nil
		st.mu.Unlock()
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := loadAccountStateBaselineLocked(ctx, sink, st); err != nil {
		// Do not mark the baseline loaded when the durable fence could not be
		// read. Apply/BeginObservation will retry on the next observation.
		st.mu.Lock()
		st.versionLoaded = false
		st.baselineErr = err
		st.mu.Unlock()
		return
	}
	st.mu.Lock()
	st.baselineErr = nil
	st.mu.Unlock()
}

func loadAccountStateBaselineLocked(ctx context.Context, sink AccountStateEventStore, st *accountState) error {
	if loader, ok := sink.(AccountStateEventLoader); ok {
		record, found, err := loader.LatestAccountStateEvent(ctx, st.accountID)
		if err != nil {
			return fmt.Errorf("read latest account state event: %w", err)
		}
		if found {
			snapshot, ok := decodeAccountStateSnapshot(record)
			if !ok {
				return fmt.Errorf("decode latest account state event for %s: malformed payload", st.accountID)
			}
			if snapshot.StateVersion == 0 {
				snapshot.StateVersion = record.StateVersion
			}
			st.mu.Lock()
			if snapshot.StateVersion >= st.snapshot.StateVersion {
				restoreSnapshotLocked(st, snapshot)
			} else {
				st.versionLoaded = true
			}
			st.mu.Unlock()
			return nil
		}
	}
	latest, err := sink.LatestAccountStateVersion(ctx, st.accountID)
	if err != nil {
		return fmt.Errorf("read latest account state version: %w", err)
	}
	st.mu.Lock()
	if latest > st.snapshot.StateVersion {
		st.snapshot.StateVersion = latest
	}
	st.versionLoaded = true
	st.mu.Unlock()
	return nil
}

func decodeAccountStateSnapshot(record AccountStateEventRecord) (AccountSnapshot, bool) {
	if len(record.Payload) == 0 {
		return AccountSnapshot{}, false
	}
	var snapshot AccountSnapshot
	if err := json.Unmarshal(record.Payload, &snapshot); err != nil {
		return AccountSnapshot{}, false
	}
	if strings.TrimSpace(snapshot.AccountID) == "" {
		snapshot.AccountID = firstNonEmptyString(record.AccountID, record.EntityID)
	}
	if snapshot.StateVersion < record.StateVersion {
		snapshot.StateVersion = record.StateVersion
	}
	if snapshot.ObservedAt.IsZero() && !record.ObservedAt.IsZero() {
		snapshot.ObservedAt = record.ObservedAt
	}
	if strings.TrimSpace(snapshot.Source) == "" {
		snapshot.Source = record.Source
	}
	if snapshot.Epoch < record.Epoch {
		snapshot.Epoch = record.Epoch
	}
	return snapshot, true
}

// restoreSnapshotLocked merges a durable snapshot without ever downgrading
// its epoch or the manager's current in-memory epoch fence. A durable ledger
// can legitimately lag an in-memory AdvanceEpoch issued by a fresh start;
// restoring its older epoch would reopen the fence to events from the previous
// run and let stale worker/quota observations overwrite the new generation.
func restoreSnapshotLocked(st *accountState, snapshot AccountSnapshot) {
	snapshot.AccountID = st.accountID
	// Preserve facts seeded from the account row when an older/partial state
	// event payload does not carry a facet. A full snapshot normally carries
	// every facet, so this only fills genuinely absent values.
	existing := st.snapshot
	if snapshot.Quota == nil {
		snapshot.Quota = existing.Quota
	}
	if snapshot.Checkin == nil {
		snapshot.Checkin = existing.Checkin
	}
	if snapshot.Health == nil {
		snapshot.Health = existing.Health
	}
	if snapshot.Catalog == nil {
		snapshot.Catalog = existing.Catalog
	}
	if snapshot.Worker == nil {
		snapshot.Worker = existing.Worker
	}
	if snapshot.Cooldown == nil {
		snapshot.Cooldown = existing.Cooldown
	}
	if snapshot.Request == nil {
		snapshot.Request = existing.Request
	}
	if snapshot.ObservedAt.IsZero() {
		snapshot.ObservedAt = existing.ObservedAt
	}
	if strings.TrimSpace(snapshot.Source) == "" {
		snapshot.Source = existing.Source
	}
	if snapshot.Epoch < st.epoch {
		snapshot.Epoch = st.epoch
	} else if snapshot.Epoch > st.epoch {
		// Restore the durable epoch fence as well as the projected field.
		// CurrentEpoch/nextStartEpoch read st.epoch, not snapshot.Epoch.
		st.epoch = snapshot.Epoch
	}
	st.snapshot = cloneAccountSnapshot(snapshot)
	st.hasState = true
	st.versionLoaded = true
	st.versions = map[AccountEventKind]uint64{}
	st.observedAt = map[AccountEventKind]time.Time{}
	for raw, version := range snapshot.FacetVersions {
		kind := AccountEventKind(raw)
		if version > 0 {
			st.versions[kind] = version
		}
	}
	for raw, observed := range snapshot.FacetObservedAt {
		kind := AccountEventKind(raw)
		if !observed.IsZero() {
			st.observedAt[kind] = observed
		}
	}
	if st.nextVersion == nil {
		st.nextVersion = map[AccountEventKind]uint64{}
	}
	for kind, version := range st.versions {
		if st.nextVersion[kind] < version {
			st.nextVersion[kind] = version
		}
	}
}

func persistAccountStateEvent(ctx context.Context, sink AccountStateEventStore, event AccountEvent, snapshot AccountSnapshot) (bool, error) {
	payload, err := json.Marshal(snapshot)
	if err != nil {
		payload = nil
	}
	record := AccountStateEventRecord{
		Scope:        "account",
		EntityID:     event.AccountID,
		AccountID:    event.AccountID,
		StateVersion: snapshot.StateVersion,
		ObservedAt:   snapshot.ObservedAt,
		Source:       snapshot.Source,
		Epoch:        snapshot.Epoch,
		EventType:    string(event.Kind),
		Payload:      payload,
	}
	return sink.AppendAccountStateEvent(ctx, record)
}

// Snapshot returns a deep-cloned immutable snapshot for one account.
func (m *AccountStateMachine) Snapshot(accountID string) (AccountSnapshot, bool) {
	if m == nil {
		return AccountSnapshot{}, false
	}
	accountID = strings.TrimSpace(accountID)
	m.mu.Lock()
	st := m.accounts[accountID]
	m.mu.Unlock()
	if st == nil {
		return AccountSnapshot{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.hasState {
		return cloneAccountSnapshot(st.snapshot), false
	}
	return cloneAccountSnapshot(st.snapshot), true
}

// Snapshots returns deep-cloned immutable snapshots for every known account,
// sorted by AccountID.
func (m *AccountStateMachine) Snapshots() []AccountSnapshot {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	states := make([]*accountState, 0, len(m.accounts))
	for _, st := range m.accounts {
		states = append(states, st)
	}
	m.mu.Unlock()
	out := make([]AccountSnapshot, 0, len(states))
	for _, st := range states {
		st.mu.Lock()
		if st.hasState {
			out = append(out, cloneAccountSnapshot(st.snapshot))
		}
		st.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AccountID < out[j].AccountID })
	return out
}

// CurrentEpoch returns the account's current durable epoch fence without
// creating state. The Manager uses it when assigning a new run generation so a
// restart can never reuse an epoch already persisted by the previous process.
func (m *AccountStateMachine) CurrentEpoch(accountID string) uint64 {
	if m == nil {
		return 0
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return 0
	}
	m.mu.Lock()
	st := m.accounts[accountID]
	m.mu.Unlock()
	if st == nil {
		return 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.epoch
}

// AdvanceEpoch raises the per-account epoch fence without emitting an event.
// A start/stop lifecycle calls this so in-flight events from the previous run
// are dropped even before the new run's first event arrives.
func (m *AccountStateMachine) AdvanceEpoch(accountID string, epoch uint64) {
	if m == nil || epoch == 0 {
		return
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return
	}
	st := m.stateFor(accountID)
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	st.mu.Lock()
	if epoch > st.epoch {
		st.epoch = epoch
		st.snapshot.Epoch = epoch
		st.versions = map[AccountEventKind]uint64{}
		st.observedAt = map[AccountEventKind]time.Time{}
		st.nextVersion = map[AccountEventKind]uint64{}
	}
	st.mu.Unlock()
}

// RestoreStateVersion raises the account's StateVersion floor, for example
// after loading the newest durable state_events version at boot.
func (m *AccountStateMachine) RestoreStateVersion(accountID string, version uint64) {
	if m == nil || version == 0 {
		return
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return
	}
	st := m.stateFor(accountID)
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	st.mu.Lock()
	if version > st.snapshot.StateVersion {
		st.snapshot.StateVersion = version
	}
	st.versionLoaded = true
	st.hasState = true
	st.mu.Unlock()
}

// RestoreSnapshot replaces the in-memory baseline with a durable snapshot.
// It is used by boot recovery when the state-event store can provide the full
// latest observation, including facet generation fences and epoch.
func (m *AccountStateMachine) RestoreSnapshot(snapshot AccountSnapshot) bool {
	if m == nil {
		return false
	}
	snapshot.AccountID = strings.TrimSpace(snapshot.AccountID)
	if snapshot.AccountID == "" {
		return false
	}
	st := m.stateFor(snapshot.AccountID)
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.baselineErr != nil && snapshot.StateVersion < st.snapshot.StateVersion {
		return false
	}
	if st.hasState && snapshot.StateVersion < st.snapshot.StateVersion {
		return false
	}
	restoreSnapshotLocked(st, snapshot)
	st.baselineErr = nil
	return true
}

// RestoreStateEvent decodes and restores one durable state-event record.
func (m *AccountStateMachine) RestoreStateEvent(record AccountStateEventRecord) bool {
	snapshot, ok := decodeAccountStateSnapshot(record)
	if !ok {
		return false
	}
	return m.RestoreSnapshot(snapshot)
}

// SeedCooldown seeds the immutable cooldown facet from the separately
// persisted cooldown rows at boot. It is a baseline restoration, not a new
// observation, so it does not bump StateVersion or emit an observer callback.
func (m *AccountStateMachine) SeedCooldown(accountID string, obs AccountCooldownObservation, observedAt time.Time) {
	if m == nil {
		return
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return
	}
	if observedAt.IsZero() {
		m.mu.Lock()
		nowFn := m.now
		m.mu.Unlock()
		if nowFn == nil {
			nowFn = time.Now
		}
		observedAt = nowFn()
	}
	st := m.stateFor(accountID)
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	st.mu.Lock()
	defer st.mu.Unlock()
	// Cooldown rows are the authoritative persisted baseline for the clock
	// facets. They are restored after the durable state-event snapshot, so the
	// seed must replace any stale cooldown image carried by that snapshot while
	// preserving the snapshot's state version, epoch and other facets.
	st.snapshot.AccountID = accountID
	if cooldownObservationHasData(&obs) {
		st.snapshot.Cooldown = cooldownStateFromObservation(&obs)
	} else {
		st.snapshot.Cooldown = nil
	}
	if st.snapshot.ObservedAt.IsZero() || st.snapshot.StateVersion == 0 {
		st.snapshot.ObservedAt = observedAt
		st.snapshot.Source = AccountEventSourceStore
	}
	st.hasState = true
}

func cooldownObservationHasData(obs *AccountCooldownObservation) bool {
	if obs == nil {
		return false
	}
	return !obs.DownUntil.IsZero() || !obs.UpstreamDownUntil.IsZero() || !obs.GatewayDownUntil.IsZero() ||
		strings.TrimSpace(obs.LastError) != "" || strings.TrimSpace(obs.LastKind) != "" ||
		obs.BackoffLevel > 0 || obs.QuotaCooldownGeneration > 0 ||
		len(obs.ModelDownUntil) > 0 || len(obs.ModelUpstreamDownUntil) > 0 ||
		len(obs.ModelGatewayDownUntil) > 0 || len(obs.ModelBackoff) > 0 || len(obs.ModelLastKind) > 0
}

// Forget drops all in-memory state for a deleted account.
func (m *AccountStateMachine) Forget(accountID string) {
	if m == nil {
		return
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return
	}
	m.mu.Lock()
	st := m.accounts[accountID]
	delete(m.accounts, accountID)
	m.mu.Unlock()
	if st != nil {
		st.applyMu.Lock()
		//lint:ignore SA2001 Intentional barrier: wait for an in-flight apply before dropping state.
		st.applyMu.Unlock()
	}
}

// SeedAccount populates the initial snapshot from persisted account facts
// loaded at boot. It never bumps StateVersion and never overwrites a snapshot
// that has already been driven by events.
func (m *AccountStateMachine) SeedAccount(account accounts.Account) {
	if m == nil || strings.TrimSpace(account.ID) == "" {
		return
	}
	m.mu.Lock()
	nowFn := m.now
	m.mu.Unlock()
	if nowFn == nil {
		nowFn = time.Now
	}
	st := m.stateFor(account.ID)
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	st.mu.Lock()
	defer st.mu.Unlock()
	if snapshotHasAccountFacts(st.snapshot) && st.baselineErr == nil {
		return
	}
	st.snapshot.AccountID = account.ID
	if account.Quota != nil {
		st.snapshot.Quota = &AccountQuotaState{
			Snapshot:  cloneQuotaSnapshot(account.Quota),
			Fact:      quotaFactFromObservation(nil, account.Quota, AccountEventSourceStore),
			Published: true,
		}
	}
	if account.LastCheckinStatus != "" || account.LastCheckinAt != "" || account.LastCheckinSource != "" {
		kind := AccountEventCheckin
		if strings.EqualFold(strings.TrimSpace(account.LastCheckinSource), "upstream") {
			kind = AccountEventCheckinStatus
		}
		obs := &AccountCheckinObservation{
			Status:    account.LastCheckinStatus,
			Message:   account.LastCheckinMsg,
			Source:    account.LastCheckinSource,
			At:        parseRFC3339OrZero(account.LastCheckinAt),
			SyncedAt:  parseRFC3339OrZero(account.LastCheckinSyncedAt),
			CheckinAt: account.LastCheckinAt,
			AutoTime:  account.CheckinAutoTime,
		}
		if obs.CheckinAt != "" && obs.Status != "success" && obs.Status != "already" {
			obs.CheckinAt = ""
		}
		st.snapshot.Checkin = checkinStateFromObservation(kind, obs, account.UpdatedAt)
	}
	if account.Status != "" || account.LastError != "" || account.RemoteUID != "" {
		st.snapshot.Health = &AccountHealthState{
			Status:    account.Status,
			LastError: account.LastError,
			Kind:      account.LastErrorKind,
			UID:       account.RemoteUID,
		}
	}
	if account.CooldownUntil != nil && !account.CooldownUntil.IsZero() {
		st.snapshot.Cooldown = cooldownStateFromObservation(&AccountCooldownObservation{
			DownUntil: *account.CooldownUntil,
		})
	}
	observedAt := account.UpdatedAt
	if observedAt.IsZero() {
		observedAt = nowFn()
	}
	if st.snapshot.ObservedAt.IsZero() || st.snapshot.StateVersion == 0 {
		st.snapshot.ObservedAt = observedAt
		st.snapshot.Source = AccountEventSourceStore
	}
	st.hasState = true
}

func snapshotHasAccountFacts(snapshot AccountSnapshot) bool {
	return snapshot.StateVersion > 0 || snapshot.Quota != nil || snapshot.Checkin != nil ||
		snapshot.Health != nil || snapshot.Catalog != nil || snapshot.Worker != nil ||
		snapshot.Cooldown != nil || snapshot.Request != nil
}

// validateAccountEvent rejects malformed events before they can mutate the
// candidate state, advance an epoch, or be persisted.
func validateAccountEvent(event AccountEvent) bool {
	switch event.Kind {
	case AccountEventQuota:
		obs := event.Quota
		return obs != nil && obs.Published && obs.Snapshot != nil
	case AccountEventCheckin, AccountEventCheckinStatus:
		return event.Checkin != nil
	case AccountEventHealth:
		return event.Health != nil
	case AccountEventCatalog:
		return event.Catalog != nil
	case AccountEventWorker:
		return event.Worker != nil
	case AccountEventCooldown:
		return event.Cooldown != nil
	case AccountEventRequest:
		return event.Request != nil
	default:
		return false
	}
}

func reduceAccountEvent(st *accountState, event AccountEvent, observedAt time.Time) (AccountSnapshot, bool) {
	if !validateAccountEvent(event) {
		return st.snapshot, false
	}
	if event.Epoch != 0 && event.Epoch < st.epoch {
		return st.snapshot, false
	}
	if event.Epoch > st.epoch {
		st.epoch = event.Epoch
		st.versions = map[AccountEventKind]uint64{}
		st.observedAt = map[AccountEventKind]time.Time{}
	}
	if event.Version != 0 {
		last := st.versions[event.Kind]
		if event.Version < last {
			return st.snapshot, false
		}
		if event.Version == last && last != 0 && !observedAt.After(st.observedAt[event.Kind]) {
			return st.snapshot, false
		}
	}

	source := normalizeAccountEventSource(event.Source)
	next := st.snapshot
	next.AccountID = event.AccountID
	switch event.Kind {
	case AccountEventQuota:
		obs := event.Quota
		next.Quota = &AccountQuotaState{
			Snapshot:           cloneQuotaSnapshot(obs.Snapshot),
			Info:               cloneProviderQuotaInfo(obs.Info),
			Fact:               quotaFactFromObservation(obs.Info, obs.Snapshot, source),
			CooldownGeneration: obs.CooldownGeneration,
			Published:          true,
		}
	case AccountEventCheckin, AccountEventCheckinStatus:
		obs := event.Checkin
		next.Checkin = checkinStateFromObservation(event.Kind, obs, observedAt)
		if event.Kind == AccountEventCheckinStatus && st.snapshot.Checkin != nil {
			// A status-only read must not erase the last verified claim time.
			if strings.TrimSpace(obs.CheckinAt) == "" {
				next.Checkin.CheckinAt = st.snapshot.Checkin.CheckinAt
			}
			if obs.At.IsZero() {
				next.Checkin.At = st.snapshot.Checkin.At
			}
		}
	case AccountEventHealth:
		obs := event.Health
		next.Health = &AccountHealthState{
			Ready: obs.Ready, Hot: obs.Hot, InFlight: obs.InFlight, Restarts: obs.Restarts,
			LastError: obs.LastError, Status: obs.Status, Kind: obs.Kind, UID: obs.UID,
		}
	case AccountEventCatalog:
		obs := event.Catalog
		next.Catalog = &AccountCatalogState{
			Models:         cloneModelInfos(obs.Models),
			ClientVersion:  obs.ClientVersion,
			VersionChannel: obs.VersionChannel,
		}
	case AccountEventWorker:
		obs := event.Worker
		next.Worker = &AccountWorkerState{
			Runtime: obs.Runtime, URL: obs.URL, State: obs.State, Restarts: obs.Restarts,
			NextRestartAt: obs.NextRestartAt, BackoffLevel: obs.BackoffLevel, LastError: obs.LastError,
		}
	case AccountEventCooldown:
		next.Cooldown = cooldownStateFromObservation(event.Cooldown)
	case AccountEventRequest:
		obs := event.Request
		next.Request = &AccountRequestState{
			Model: obs.Model, Kind: obs.Kind, Source: obs.Source, Message: obs.Message,
			Cooldown: obs.Cooldown, Hard: obs.Hard, Status: obs.Status, Code: obs.Code,
			Type: obs.Type, RetryAfter: obs.RetryAfter, Success: obs.Success,
		}
	default:
		return st.snapshot, false
	}

	next.StateVersion = st.snapshot.StateVersion + 1
	next.ObservedAt = observedAt
	next.Source = source
	next.Epoch = st.epoch
	if event.Version != 0 {
		if st.versions == nil {
			st.versions = map[AccountEventKind]uint64{}
		}
		if st.observedAt == nil {
			st.observedAt = map[AccountEventKind]time.Time{}
		}
		st.versions[event.Kind] = event.Version
		st.observedAt[event.Kind] = observedAt
	}
	next.FacetVersions = eventKindVersionsSnapshot(st.versions)
	next.FacetObservedAt = eventKindTimesSnapshot(st.observedAt)
	st.snapshot = next
	st.hasState = true
	return next, true
}

func normalizeAccountEventSource(source string) string {
	source = strings.TrimSpace(source)
	if source == "" {
		return AccountEventSourceUnknown
	}
	return source
}

func checkinStateFromObservation(kind AccountEventKind, obs *AccountCheckinObservation, observedAt time.Time) *AccountCheckinState {
	state := &AccountCheckinState{
		Status: obs.Status, Message: obs.Message, Source: obs.Source,
		At: obs.At, SyncedAt: obs.SyncedAt, CheckinAt: obs.CheckinAt, AutoTime: obs.AutoTime,
		RewardCredits: obs.RewardCredits, Streak: obs.Streak,
	}
	result := providers.CheckinResult{Status: obs.Status, Message: obs.Message, RewardCredits: obs.RewardCredits}
	contractSource := providers.CheckinSourceClaim
	if kind == AccountEventCheckinStatus || strings.EqualFold(strings.TrimSpace(obs.Source), "upstream") {
		contractSource = providers.CheckinSourceStatus
	}
	contract := providers.CheckinContractFromResult(result, contractSource)
	if kind == AccountEventCheckin && (obs.Status == "success" || obs.Status == "already") &&
		!strings.EqualFold(strings.TrimSpace(obs.Source), "upstream") {
		at := obs.At
		if at.IsZero() {
			// Recovery from a persisted account row with no timestamp and no
			// contract must not invent verification time from the current clock.
			if obs.Contract == nil {
				contract.Source = providers.CheckinSourceStatus
			} else {
				at = observedAt
			}
		}
		if !at.IsZero() && contract.Source != providers.CheckinSourceStatus &&
			!(obs.Status == "already" && providers.CheckinClaimProvisional(at)) {
			contract.VerifiedAt = at.UTC().Format(time.RFC3339Nano)
		}
	}
	if obs.Contract != nil {
		contract = *obs.Contract
	}
	state.Contract = &contract
	return state
}

func quotaFactFromObservation(info *providers.QuotaInfo, snapshot *accounts.QuotaSnapshot, source string) *providers.QuotaFact {
	if snapshot == nil {
		return nil
	}
	// Establish confidence from explicit upstream evidence. A persisted
	// snapshot alone is not proof that a numeric zero is a confirmed quota:
	// legacy worker/forced shapes can contain only placeholders. Explicit
	// presence bits, positive usage/capacity or an exceeded flag are
	// confirmation; otherwise keep the raw numbers for display but mark the
	// fact estimated/unknown so routing never treats it as free capacity.
	confidence := providers.QuotaConfidenceUnknown
	hasExplicit := false
	if info != nil {
		hasExplicit = len(info.Windows) > 0 || len(info.Packages) > 0 ||
			info.Exceeded || info.Total > 0 || info.Used > 0 || info.Remaining > 0 || info.RemainingReported ||
			info.Percentage > 0 || info.HasAddOn || info.HasResourcePackage ||
			info.AddOnAvailable != nil || info.ResourcePackageAvailable != nil
		if hasExplicit && len(info.Windows) > 0 && !quotaWindowsHaveNumericEvidence(info.Windows) && len(info.Packages) == 0 &&
			!info.RemainingReported && info.Total == 0 && info.Used == 0 && info.Remaining == 0 && info.Percentage == 0 &&
			!info.Exceeded && !info.HasAddOn && !info.HasResourcePackage {
			// A label-only window (for example a subscription plan name without
			// any numeric quota) is not capacity evidence.
			hasExplicit = false
		}
	} else {
		hasExplicit = snapshot.Exceeded || snapshot.HasAddOn || snapshot.HasResourcePackage ||
			len(snapshot.Windows) > 0 || len(snapshot.Packages) > 0 ||
			snapshot.Total > 0 || snapshot.Used > 0 || snapshot.Remaining > 0 ||
			snapshot.Percentage > 0
	}
	if hasExplicit {
		confidence = providers.QuotaConfidenceConfirmed
	}
	fact := &providers.QuotaFact{
		Unit:       snapshot.Unit,
		FetchedAt:  snapshot.FetchedAt,
		Source:     source,
		Confidence: confidence,
	}
	if hasExplicit {
		fact.Total = providers.Float64Ptr(snapshot.Total)
		fact.Remaining = providers.Float64Ptr(snapshot.Remaining)
	}
	if source == AccountEventSourceWorker || source == AccountEventSourceForced {
		// Worker/forced images have no raw presence bits. If they still
		// reported positive capacity, the snapshot is an estimate rather than
		// an authoritative confirmed fact.
		if hasExplicit && providers.QuotaConfidence(confidence) == providers.QuotaConfidenceConfirmed {
			fact.Confidence = providers.QuotaConfidenceEstimated
		}
	}
	if info != nil {
		fact.Windows = append([]providers.QuotaWindow(nil), info.Windows...)
		fact.Packages = append([]providers.QuotaPackage(nil), info.Packages...)
	} else {
		fact.Windows = quotaInfoWindowsFromSnapshot(snapshot.Windows)
		if len(snapshot.Packages) > 0 {
			fact.Packages = make([]providers.QuotaPackage, 0, len(snapshot.Packages))
			for _, pkg := range snapshot.Packages {
				fact.Packages = append(fact.Packages, providers.QuotaPackage{
					Remain: pkg.Remain, Used: pkg.Used, Size: pkg.Size, Unit: pkg.Unit,
					Scope: pkg.Scope, EndsAt: pkg.EndsAt, EndTime: pkg.EndTime,
				})
			}
		}
	}
	for _, window := range fact.Windows {
		if strings.TrimSpace(window.ResetAt) != "" {
			fact.ResetAt = strings.TrimSpace(window.ResetAt)
			break
		}
	}
	if fact.ResetAt == "" {
		fact.ResetAt = strings.TrimSpace(snapshot.PeriodEndDate)
	}
	payload, err := json.Marshal(info)
	if err != nil || info == nil {
		payload, err = json.Marshal(snapshot)
	}
	if err == nil && len(payload) > 0 {
		sum := sha256.Sum256(payload)
		fact.RawPayloadHash = fmt.Sprintf("%x", sum[:])
	}
	return fact
}

func cooldownStateFromObservation(obs *AccountCooldownObservation) *AccountCooldownState {
	if obs == nil {
		return nil
	}
	return &AccountCooldownState{
		DownUntil: obs.DownUntil, UpstreamDownUntil: obs.UpstreamDownUntil, GatewayDownUntil: obs.GatewayDownUntil,
		UpstreamKind: obs.UpstreamKind, GatewayKind: obs.GatewayKind,
		LastError: obs.LastError, LastKind: obs.LastKind, BackoffLevel: obs.BackoffLevel,
		ModelDownUntil:          cloneTimeMap(obs.ModelDownUntil),
		ModelUpstreamDownUntil:  cloneTimeMap(obs.ModelUpstreamDownUntil),
		ModelGatewayDownUntil:   cloneTimeMap(obs.ModelGatewayDownUntil),
		ModelBackoff:            cloneIntMap(obs.ModelBackoff),
		ModelLastKind:           cloneStringMap(obs.ModelLastKind),
		QuotaCooldownGeneration: obs.QuotaCooldownGeneration,
	}
}

func cloneAccountSnapshot(snapshot AccountSnapshot) AccountSnapshot {
	out := snapshot
	out.FacetVersions = cloneStringUint64Map(snapshot.FacetVersions)
	out.FacetObservedAt = cloneStringTimeMap(snapshot.FacetObservedAt)
	if snapshot.Quota != nil {
		q := *snapshot.Quota
		q.Snapshot = cloneQuotaSnapshot(snapshot.Quota.Snapshot)
		q.Info = cloneProviderQuotaInfo(snapshot.Quota.Info)
		if snapshot.Quota.Fact != nil {
			fact := snapshot.Quota.Fact.Clone()
			q.Fact = &fact
		}
		out.Quota = &q
	}
	if snapshot.Checkin != nil {
		c := *snapshot.Checkin
		if c.Contract != nil {
			contract := *c.Contract
			c.Contract = &contract
		}
		out.Checkin = &c
	}
	if snapshot.Health != nil {
		h := *snapshot.Health
		out.Health = &h
	}
	if snapshot.Catalog != nil {
		c := *snapshot.Catalog
		c.Models = cloneModelInfos(c.Models)
		out.Catalog = &c
	}
	if snapshot.Worker != nil {
		w := *snapshot.Worker
		out.Worker = &w
	}
	if snapshot.Cooldown != nil {
		c := *snapshot.Cooldown
		c.ModelDownUntil = cloneTimeMap(c.ModelDownUntil)
		c.ModelUpstreamDownUntil = cloneTimeMap(c.ModelUpstreamDownUntil)
		c.ModelGatewayDownUntil = cloneTimeMap(c.ModelGatewayDownUntil)
		c.ModelBackoff = cloneIntMap(c.ModelBackoff)
		c.ModelLastKind = cloneStringMap(c.ModelLastKind)
		out.Cooldown = &c
	}
	if snapshot.Request != nil {
		r := *snapshot.Request
		out.Request = &r
	}
	return out
}

func cloneProviderQuotaInfo(info *providers.QuotaInfo) *providers.QuotaInfo {
	if info == nil {
		return nil
	}
	out := *info
	if info.ExpiringSoonCredits != nil {
		v := *info.ExpiringSoonCredits
		out.ExpiringSoonCredits = &v
	}
	if info.AddOnAvailable != nil {
		v := *info.AddOnAvailable
		out.AddOnAvailable = &v
	}
	if info.ResourcePackageAvailable != nil {
		v := *info.ResourcePackageAvailable
		out.ResourcePackageAvailable = &v
	}
	if info.Overage != nil {
		overage := *info.Overage
		out.Overage = &overage
	}
	out.Windows = append([]providers.QuotaWindow(nil), info.Windows...)
	out.Packages = append([]providers.QuotaPackage(nil), info.Packages...)
	return &out
}

func cloneModelInfos(models []providers.ModelInfo) []providers.ModelInfo {
	if len(models) == 0 {
		return nil
	}
	out := make([]providers.ModelInfo, len(models))
	for i, model := range models {
		out[i] = model
		out[i].Capabilities.ReasoningOptions = append([]string(nil), model.Capabilities.ReasoningOptions...)
		out[i].Capabilities.ReasoningOptionValues = append([]string(nil), model.Capabilities.ReasoningOptionValues...)
	}
	return out
}

func cloneEventKindVersions(in map[AccountEventKind]uint64) map[AccountEventKind]uint64 {
	if len(in) == 0 {
		return nil
	}
	out := make(map[AccountEventKind]uint64, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneEventKindTimes(in map[AccountEventKind]time.Time) map[AccountEventKind]time.Time {
	if len(in) == 0 {
		return nil
	}
	out := make(map[AccountEventKind]time.Time, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func eventKindVersionsSnapshot(in map[AccountEventKind]uint64) map[string]uint64 {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]uint64, len(in))
	for k, v := range in {
		if v > 0 {
			out[string(k)] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func eventKindTimesSnapshot(in map[AccountEventKind]time.Time) map[string]time.Time {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]time.Time, len(in))
	for k, v := range in {
		if !v.IsZero() {
			out[string(k)] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneStringUint64Map(in map[string]uint64) map[string]uint64 {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]uint64, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneStringTimeMap(in map[string]time.Time) map[string]time.Time {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]time.Time, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneTimeMap(in map[string]time.Time) map[string]time.Time {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]time.Time, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneIntMap(in map[string]int) map[string]int {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]int, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func parseRFC3339OrZero(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return parsed
}
