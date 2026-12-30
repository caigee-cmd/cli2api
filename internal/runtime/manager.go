package runtime

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/events"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

var errManagerClosed = errors.New("account manager closed")

type ManagerConfig struct {
	DataDir         string
	BasePort        int
	NodeBinary      string
	DaemonPath      string
	QoderCLIPath    string
	QoderCNCLIPath  string
	TemplatePath    string
	ProxyAPIKey     string
	ProxyURL        string
	MaxLogWriters   io.Writer
	RestartDelay    time.Duration
	RestartMaxDelay time.Duration
	// StartupTimeout bounds how long a freshly spawned child-process worker may
	// stay unreachable before the watchdog restarts it with backoff. Zero uses
	// defaultWorkerStartupTimeout.
	StartupTimeout time.Duration
}

type ManagedProcess interface {
	URL() string
	Done() <-chan error
	Stop() error
	// PID returns the OS process ID, or 0 when the process is not running or the
	// starter does not spawn an external process.
	PID() int
}

type ProcessStarter interface {
	Start(context.Context, Account, string, int) (ManagedProcess, error)
}

// ProxyConfigurableStarter lets the manager push the global outbound proxy to a
// starter that can apply it to newly spawned workers. Kept optional so test
// starters need not implement it.
type ProxyConfigurableStarter interface {
	SetProxyURL(string)
}

// APIKeyConfigurableStarter is the sibling of ProxyConfigurableStarter for the
// manager's proxy API key.
type APIKeyConfigurableStarter interface {
	SetProxyAPIKey(string)
}

// WorkBuddyMaintainer is the Phase N ops surface. Implemented by
// workbuddy.Client; kept narrow so accounts does not grow a generic
// check-in capability on AccountProber.
type WorkBuddyMaintainer interface {
	DailyCheckin(ctx context.Context, accountID string) (string, error)
	Keepalive(ctx context.Context, accountID string) error
}

type Manager struct {
	config                ManagerConfig
	store                 AccountStore
	poolState             PoolStateStore
	starter               ProcessStarter
	pool                  *Pool
	providers             *providers.Registry
	workbuddy             WorkBuddyMaintainer
	catalogHealthRecorder CatalogHealthRecorder
	checkinRunning        map[string]bool
	// checkinEpoch increments when a real claim starts. Read-only status probes
	// capture it before network I/O and may commit only if no claim superseded
	// their observation. Guarded by mu.
	checkinEpoch         map[string]uint64
	checkinStatusRunning bool
	// checkinCommitMu serializes per-account check-in claim/status SQLite
	// commits without holding the global Manager lock across store I/O.
	checkinCommitMu map[string]*sync.Mutex
	// accountState is the per-account event-sourced state machine. It owns
	// account state versions and provenance; the routing pool consumes
	// immutable AccountSnapshot projections via projectAccountSnapshot.
	accountState *AccountStateMachine
	// poolObsMu guards the per-account pool-observer delivery fence and the
	// short suppression window used when runtime itself mutates the pool (so a
	// quota/check-in/operator cooldown clear is not misclassified as a request
	// outcome).
	poolObsMu           sync.Mutex
	poolObsVersions     map[string]uint64
	poolRequestSuppress map[string]int
	mu                  sync.Mutex
	// bgClosed/bgWG track auxiliary goroutines (check-in status sync, model
	// catalog refresh) that touch the pool or store. Close stops new ones,
	// cancels runCtx, and waits for them before the backing store closes so
	// SQLite never has an in-flight query during shutdown.
	bgClosed bool
	bgWG     sync.WaitGroup
	// staleQuotaRunning is the single-flight guard for the background
	// stale-quota sweep. A sweep can take up to 10s per stale account, so the
	// maintenance loop starts it as a tracked background task instead of
	// running it inline; the guard keeps two sweeps from overlapping and
	// fighting over the per-account probe ladder. Guarded by mu.
	staleQuotaRunning bool
	processes         map[string]ManagedProcess
	restarts          map[string]int
	restartBackoff    map[string]int
	recovering        map[string]bool
	recoverPending    map[string]string
	// startEpoch increments whenever an external start claims an account. A
	// recovery goroutine captures the epoch when launched and abandons its
	// state writes once the epoch moves, so a re-enable cannot be clobbered
	// by the previous recovery pass. Guarded by mu.
	startEpoch map[string]uint64
	// recoverUnwindHook runs (tests only) as a recovery goroutine starts unwinding.
	recoverUnwindHook func(id string)
	recoverDone       sync.WaitGroup
	nextPort          int
	ports             map[string]int
	usedPorts         map[int]string
	freePorts         []int
	watchWG           sync.WaitGroup
	httpClient        *http.Client
	runCtx            context.Context
	cancel            context.CancelFunc
	// The persistence path is one mutex-guarded goroutine. The dirty set
	// is keyed by account ID and merged on enqueue: a stale snapshot (older
	// StateVersion) that arrives after a newer one is discarded, so the final
	// persisted state is the newest pool state regardless of observer-arrival
	// order (the observer runs after p.mu is released, so two concurrent
	// mutations can enqueue out of production order). Keying by account ID
	// also bounds the set's size to the number of accounts — it cannot grow
	// without limit under DB pressure the way an unbounded FIFO would. Close
	// sets a closed flag under the same lock (no channel to close, no
	// send-on-closed panic); Flush enqueues a marker that fires only once the
	// dirty set has drained to empty, so everything enqueued before the flush
	// is persisted before Flush returns.
	persistMu         sync.Mutex
	persistCond       *sync.Cond
	persistDirty      map[string]Item   // accountID -> latest snapshot (merge on enqueue)
	persistFlushes    []chan struct{}   // ordered flush markers, fire when dirty set drains
	persistedVersions map[string]uint64 // accountID -> last version written to SQLite
	persistClosed     bool
	persistCloseCh    chan struct{} // closed by Close(); drainer's retry backoff watches it
	persistDone       sync.WaitGroup

	// Serializes ReloadProxyURL so two settings PATCHes cannot interleave
	// stop/start cycles. proxyReloadPending stays true while the applied global
	// proxy differs from what the running workers use (a reload attempt failed,
	// or one was never made), so resubmitting the same value can still retry
	// instead of being treated as a no-op. Guarded by mu.
	proxyReloadMu      sync.Mutex
	proxyReloadPending bool

	// events publishes real console state changes. A check-in claim and a
	// read-only status sync use different event types.
	events *events.Bus

	// Latest resource sample (server + workers), published by the maintenance
	// loop ticker or lazily on first read. atomic.Pointer, never nil after a
	// successful sampleResources call.
	resources atomic.Pointer[ResourceSnapshot]
	resMu     sync.Mutex       // serializes sampleResources
	cpuPrev   map[int]procTime // pid -> last jiffies sample for CPU% deltas

	// quotaProbeLevels tracks, per account ID, how many consecutive stale-quota
	// sweeps have re-fetched a snapshot that still reported Exceeded. It drives
	// the per-account backoff in refreshStaleQuota so a genuinely exhausted
	// account is probed on a daily-ish cadence instead of every five minutes.
	// Only mutated by the maintenance loop; guarded by quotaProbeMu because
	// account removal can race with the sweep.
	quotaProbeMu     sync.Mutex
	quotaProbeLevels map[string]int

	// FEFO completion refreshes coalesce per account. A completion during an
	// in-flight fetch marks it dirty for one further fetch, not another
	// goroutine. Guarded by mu; Close cancels and waits before the backing
	// store is closed.
	quotaAfterUse     map[string]bool
	quotaAfterUseDone sync.WaitGroup

	// All provider quota fetches for one account share a gate so an older,
	// slow request cannot persist after a newer one (boot/manual/check-in,
	// maintenance sweep, and FEFO after-use all pass through
	// fetchProviderQuota). Guarded by quotaFetchMu; gates are reference-counted
	// and removed when idle.
	quotaFetchMu    sync.Mutex
	quotaFetchGates map[string]*quotaFetchGate

	// healthFailures counts consecutive liveness probe failures per worker
	// account. The maintenance loop's workerLiveness watchdog increments it on
	// each failed /health probe and clears it on success; reaching
	// workerLivenessThreshold triggers restartStuckWorker, which removes the
	// process from the table, stops it, then calls beginAccountRecovery to
	// reboot the stuck worker. Guarded by mu.
	healthFailures map[string]int

	// reconcileAt remembers, per worker account, when the liveness watchdog last
	// re-ran the full account refresh for a worker that answers /health but is
	// still absent from routing (see reconcileUnreadyWorker). It keeps a worker
	// that stays legitimately unready — waiting for login, for example — from
	// being re-probed on every 30s tick. Guarded by mu.
	reconcileAt map[string]time.Time

	// in-process accounts have no child-process watchdog. When one transient
	// Probe error takes the account out of routing, this bounded maintenance
	// sweep retries it with per-account exponential backoff. inProcessRecoveryMu
	// coalesces complete sweeps; the state map is guarded by mu and pruned with
	// the pool so it stays bounded by the current account count.
	inProcessRecoveryMu sync.Mutex
	inProcessRecovery   map[string]inProcessRecoveryState
	// inProcessProbeMu guards per-account Probe gates. A gate serializes the
	// complete health/status apply path without holding a global lock across
	// network I/O; entries are reference-counted and removed when idle.
	inProcessProbeMu    sync.Mutex
	inProcessProbeGates map[string]*inProcessProbeGate

	// catalogMu guards automatic catalog-refresh backoff and repeated-failure
	// log throttling. A failed L0 refresh (for example a custom account whose
	// upstream group is closed) must not be retried on every incoming request
	// or log the same line continuously. catalogClock is a test seam.
	catalogMu            sync.Mutex
	catalogRetryAt       map[string]time.Time
	catalogLogs          map[string]catalogLogState
	catalogFailures      map[string]int
	catalogInflight      map[string]*catalogAttempt
	catalogEnsureRunning atomic.Bool
	catalogClock         func() time.Time
}

func NewManager(config ManagerConfig, store AccountStore, starter ProcessStarter) *Manager {
	if config.BasePort <= 0 {
		config.BasePort = 32100
	}
	if config.RestartDelay <= 0 {
		config.RestartDelay = time.Second
	}
	if config.RestartMaxDelay <= 0 {
		config.RestartMaxDelay = time.Minute
	}
	if config.RestartMaxDelay < config.RestartDelay {
		config.RestartMaxDelay = config.RestartDelay
	}
	if starter == nil {
		starter = NewExecStarter(config)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	manager := &Manager{
		config:              config,
		store:               store,
		poolState:           store,
		starter:             starter,
		pool:                NewPool(nil, nil),
		processes:           map[string]ManagedProcess{},
		restarts:            map[string]int{},
		restartBackoff:      map[string]int{},
		recovering:          map[string]bool{},
		recoverPending:      map[string]string{},
		startEpoch:          map[string]uint64{},
		nextPort:            config.BasePort,
		ports:               map[string]int{},
		usedPorts:           map[int]string{},
		httpClient:          providers.NewHTTPClient(2 * time.Second),
		runCtx:              runCtx,
		cancel:              cancel,
		persistDirty:        map[string]Item{},
		persistedVersions:   map[string]uint64{},
		persistCloseCh:      make(chan struct{}),
		cpuPrev:             map[int]procTime{},
		quotaProbeLevels:    map[string]int{},
		healthFailures:      map[string]int{},
		checkinEpoch:        map[string]uint64{},
		reconcileAt:         map[string]time.Time{},
		inProcessRecovery:   map[string]inProcessRecoveryState{},
		inProcessProbeGates: map[string]*inProcessProbeGate{},
		catalogRetryAt:      map[string]time.Time{},
		catalogLogs:         map[string]catalogLogState{},
		catalogFailures:     map[string]int{},
		catalogInflight:     map[string]*catalogAttempt{},
		catalogClock:        time.Now,
		events:              events.NewBus(),
		checkinCommitMu:     map[string]*sync.Mutex{},
		accountState:        NewAccountStateMachine(),
		poolObsVersions:     map[string]uint64{},
		poolRequestSuppress: map[string]int{},
	}
	manager.accountState.SetObserver(manager.projectAccountSnapshot)
	if sink := adaptAccountStateEventStore(store); sink != nil {
		manager.accountState.SetEventStore(sink)
	}
	manager.persistCond = sync.NewCond(&manager.persistMu)
	manager.persistDone.Add(1)
	go manager.drainCooldowns()
	manager.pool.SetObserver(func(item Item) {
		// Record the pool's immutable cooldown image in the account state
		// machine before persistence/event fan-out.
		manager.observePoolState(item)
		// Merge into the per-account dirty set. The snapshot was cloned
		// under p.mu and stamped with StateVersion there; the observer runs
		// after p.mu is released, so two concurrent mutations can enqueue out
		// of production order. The version check discards a stale snapshot
		// (older version already in the set), so the dirty set always holds
		// the newest-known state per account. Keying by account ID bounds the
		// set's size to the number of accounts.
		manager.persistMu.Lock()
		if !manager.persistClosed {
			if existing, ok := manager.persistDirty[item.ID]; !ok || item.StateVersion >= existing.StateVersion {
				manager.persistDirty[item.ID] = item
				manager.persistCond.Signal()
			}
		}
		manager.persistMu.Unlock()
		manager.publishAccount(item)
	})
	return manager
}

// SubscribeEvents exposes the state-change stream to the console facade.
func (m *Manager) SubscribeEvents(lastSeq uint64) (<-chan events.Event, func()) {
	if m == nil || m.events == nil {
		ch := make(chan events.Event)
		close(ch)
		return ch, func() {}
	}
	return m.events.Subscribe(lastSeq)
}

func (m *Manager) publishAccount(item Item) {
	if m == nil || m.events == nil {
		return
	}
	state := events.AccountState{
		AccountID:            item.ID,
		RuntimeState:         item.RuntimeState,
		ModelCooldowns:       activeModelCooldowns(item.ModelDownUntil),
		ModelCooldownSources: activeModelCooldownSources(item),
		LastError:            item.LastError,
		LastKind:             item.LastKind,
	}
	if item.Ready != nil {
		state.Ready = *item.Ready
	}
	if !item.DownUntil.IsZero() {
		state.CooldownUntil = item.DownUntil.UTC().Format(time.RFC3339)
	}
	now := time.Now()
	if !item.UpstreamDownUntil.IsZero() && now.Before(item.UpstreamDownUntil) {
		state.UpstreamDownUntil = item.UpstreamDownUntil.UTC().Format(time.RFC3339)
	}
	if !item.GatewayDownUntil.IsZero() && now.Before(item.GatewayDownUntil) {
		state.GatewayDownUntil = item.GatewayDownUntil.UTC().Format(time.RFC3339)
	}
	m.events.Publish(events.TypeAccount, item.ID, "", state)
}

// drainCooldowns persists pool state changes for one account at a time,
// draining the per-account dirty set to empty before signaling any flush.
// Because each entry in the dirty set is the newest-known snapshot for its
// account (stale versions are discarded on enqueue), draining the whole set
// to empty guarantees the final persisted state is the newest pool state. A
// flush marker fires only once the dirty set is empty, so everything enqueued
// before the flush call is persisted before Flush returns.
func (m *Manager) drainCooldowns() {
	defer m.persistDone.Done()
	ctx := context.Background()
	for {
		m.persistMu.Lock()
		for len(m.persistDirty) == 0 && len(m.persistFlushes) == 0 && !m.persistClosed {
			m.persistCond.Wait()
		}
		// Drain the whole dirty set before firing any flush so a flush
		// caller sees every account's newest state on disk.
		if len(m.persistDirty) == 0 {
			if len(m.persistFlushes) > 0 {
				flushes := m.persistFlushes
				m.persistFlushes = nil
				m.persistMu.Unlock()
				for _, done := range flushes {
					close(done)
				}
				continue
			}
			if m.persistClosed {
				m.persistMu.Unlock()
				return
			}
			m.persistMu.Unlock()
			continue
		}
		// Pick a stable account (lowest ID) for deterministic drain order.
		id := ""
		for k := range m.persistDirty {
			if id == "" || k < id {
				id = k
			}
		}
		item := m.persistDirty[id]
		delete(m.persistDirty, id)
		// Discard a snapshot that is older than what is already on disk:
		// a newer mutation may have already been persisted while this older
		// snapshot was sitting in the dirty set. Without this guard, a
		// late-arriving stale snapshot would overwrite the newer SQLite state.
		if persisted, ok := m.persistedVersions[id]; ok && item.StateVersion <= persisted {
			m.persistMu.Unlock()
			continue
		}
		m.persistMu.Unlock()

		err := m.poolState.RecordPoolState(ctx, poolStateFromItem(item))
		if err == nil {
			err = m.poolState.SaveCooldowns(ctx, item.ID, cooldownRows(item))
		}
		m.persistMu.Lock()
		if err != nil {
			// The write failed (SQLite locked, disk error, connection). Put
			// the snapshot back into the dirty set so it is retried; if a
			// newer snapshot arrived in the meantime the merge's version
			// check keeps the newer one. Only advance persistedVersions on
			// success, otherwise a later stale snapshot could be discarded
			// even though the newer state never reached SQLite. Log the
			// error and back off before the next attempt to avoid a hot
			// spin against a stuck DB.
			log.Printf("persist cooldown account=%s version=%d: %v", id, item.StateVersion, err)
			if existing, ok := m.persistDirty[id]; !ok || item.StateVersion >= existing.StateVersion {
				m.persistDirty[id] = item
			}
			m.persistMu.Unlock()
			// Back off, but stay responsive to shutdown. Close() sets
			// persistClosed and closes persistCloseCh, then waits for the
			// drainer; if the backoff only watched runCtx (which Close
			// cancels only AFTER the wait), a stuck DB would block Close
			// forever. Watching persistCloseCh lets the drainer exit on
			// shutdown, abandoning the unsaved dirty state — on a
			// persistent DB outage there is nothing to persist.
			select {
			case <-time.After(persistRetryBackoff):
			case <-m.runCtx.Done():
				return
			case <-m.persistCloseCh:
				return
			}
			continue
		}
		// Record the persisted version under the lock so a stale snapshot
		// enqueued later is discarded before it can overwrite this state.
		if m.persistedVersions[id] < item.StateVersion {
			m.persistedVersions[id] = item.StateVersion
		}
		m.persistMu.Unlock()
	}
}

// Flush waits for all cooldown writes queued so far to be persisted. The
// marker fires only once the dirty set has drained to empty, so every
// account's newest state enqueued before this call is persisted before
// Flush returns.
func (m *Manager) Flush() {
	if m == nil || m.persistCond == nil {
		return
	}
	done := make(chan struct{})
	m.persistMu.Lock()
	if m.persistClosed {
		m.persistMu.Unlock()
		return
	}
	m.persistFlushes = append(m.persistFlushes, done)
	m.persistCond.Signal()
	m.persistMu.Unlock()
	select {
	case <-done:
	case <-m.runCtx.Done():
	}
}

// cooldownRows flattens one pool item into persisted cooldown rows: the
// account-wide cooldown plus any model-scoped ones. Each row carries the
// backoff ladder and previous kind for its own scope so per-model backoff
// and last-kind survive restart without cross-model confusion. Upstream and
// gateway clocks are stored as separate rows (source column).
func cooldownRows(item Item) []CooldownRow {
	rows := make([]CooldownRow, 0, 2+len(item.ModelUpstreamDownUntil)+len(item.ModelGatewayDownUntil))
	appendAccount := func(source string, until time.Time, kind string) {
		if until.IsZero() {
			return
		}
		if kind == "" {
			// Legacy snapshots only populated LastKind.
			kind = item.LastKind
		}
		rows = append(rows, CooldownRow{
			AccountID: item.ID, Source: source, DownUntil: until,
			BackoffLevel: item.BackoffLevel, Kind: kind, Message: item.LastError,
		})
	}
	appendAccount(accounts.CooldownSourceUpstream, item.UpstreamDownUntil, item.UpstreamKind)
	appendAccount(accounts.CooldownSourceGateway, item.GatewayDownUntil, item.GatewayKind)
	// Legacy single DownUntil without split clocks: persist as upstream.
	if item.UpstreamDownUntil.IsZero() && item.GatewayDownUntil.IsZero() && !item.DownUntil.IsZero() {
		appendAccount(accounts.CooldownSourceUpstream, item.DownUntil, "")
	}
	appendModel := func(source string, byModel map[string]time.Time) {
		for model, until := range byModel {
			if until.IsZero() {
				continue
			}
			level := 0
			if item.ModelBackoff != nil {
				level = item.ModelBackoff[model]
			}
			kind := item.LastKind
			if item.ModelLastKind != nil {
				if mk, ok := item.ModelLastKind[model]; ok && mk != "" {
					kind = mk
				}
			}
			rows = append(rows, CooldownRow{
				AccountID: item.ID, Model: model, Source: source, DownUntil: until,
				BackoffLevel: level, Kind: kind, Message: item.LastError,
				ModelKind: kind,
			})
		}
	}
	appendModel(accounts.CooldownSourceUpstream, item.ModelUpstreamDownUntil)
	appendModel(accounts.CooldownSourceGateway, item.ModelGatewayDownUntil)
	// Legacy ModelDownUntil-only rows (tests / mid-upgrade snapshots).
	if len(item.ModelUpstreamDownUntil) == 0 && len(item.ModelGatewayDownUntil) == 0 {
		appendModel(accounts.CooldownSourceUpstream, item.ModelDownUntil)
	}
	return rows
}

// restoreCooldowns reloads persisted cooldowns into the pool after accounts
// are registered. Managed updates recreate the container regularly, and
// without this a rate-limited account would be retried immediately on boot.
func (m *Manager) restoreCooldowns(ctx context.Context) {
	m.restoreCooldownsAt(ctx, time.Now().UTC())
}

func (m *Manager) restoreCooldownsAt(ctx context.Context, now time.Time) {
	if m == nil || m.poolState == nil || m.pool == nil {
		return
	}
	rows, err := m.poolState.LoadCooldowns(ctx)
	if err != nil {
		log.Printf("restore cooldowns: %v", err)
		return
	}
	restored := 0
	restoredItems := map[string]Item{}
	for _, row := range rows {
		item, ok := m.pool.ByID(row.AccountID)
		if !ok {
			continue
		}
		source := accounts.NormalizeCooldownSource(row.Source)
		if row.Model == "" {
			level := clampBackoffLevel(row.BackoffLevel)
			if level > item.BackoffLevel {
				item.BackoffLevel = level
			}
			until := clampRestoredCooldown(row.DownUntil, row.Kind, row.Message, now)
			if source == accounts.CooldownSourceGateway {
				item.GatewayDownUntil = until
				if row.Kind != "" {
					item.GatewayKind = row.Kind
				}
			} else {
				item.UpstreamDownUntil = until
				if row.Kind != "" {
					item.UpstreamKind = row.Kind
				}
			}
			item.DownUntil = laterCooldownTime(item.UpstreamDownUntil, item.GatewayDownUntil)
		} else {
			// Model-scoped row: restore only the model's own backoff,
			// not the account-wide ladder. Writing the model's level into
			// item.BackoffLevel would pollute the account-level ladder so
			// that a later account-wide failure starts at the model's
			// level instead of 0. The account-wide BackoffLevel is
			// restored exclusively from the account-wide row above.
			kind := row.ModelKind
			if strings.TrimSpace(kind) == "" {
				kind = row.Kind
			}
			until := clampRestoredCooldown(row.DownUntil, kind, row.Message, now)
			if source == accounts.CooldownSourceGateway {
				if item.ModelGatewayDownUntil == nil {
					item.ModelGatewayDownUntil = map[string]time.Time{}
				}
				item.ModelGatewayDownUntil[row.Model] = until
			} else {
				if item.ModelUpstreamDownUntil == nil {
					item.ModelUpstreamDownUntil = map[string]time.Time{}
				}
				item.ModelUpstreamDownUntil[row.Model] = until
			}
			if item.ModelDownUntil == nil {
				item.ModelDownUntil = map[string]time.Time{}
			}
			var up, gw time.Time
			if item.ModelUpstreamDownUntil != nil {
				up = item.ModelUpstreamDownUntil[row.Model]
			}
			if item.ModelGatewayDownUntil != nil {
				gw = item.ModelGatewayDownUntil[row.Model]
			}
			item.ModelDownUntil[row.Model] = laterCooldownTime(up, gw)
			if level := clampBackoffLevel(row.BackoffLevel); level > 0 {
				if item.ModelBackoff == nil {
					item.ModelBackoff = map[string]int{}
				}
				if level > item.ModelBackoff[row.Model] {
					item.ModelBackoff[row.Model] = level
				}
			}
			if row.ModelKind != "" {
				if item.ModelLastKind == nil {
					item.ModelLastKind = map[string]string{}
				}
				if item.ModelLastKind[row.Model] == "" {
					item.ModelLastKind[row.Model] = row.ModelKind
				}
			}
		}
		m.pool.Upsert(item)
		restoredItems[item.ID] = item
		restored++
	}
	if m.accountState != nil {
		for id, item := range restoredItems {
			// The state-event snapshot may carry the latest quota cooldown
			// generation even though cooldown rows are authoritative for the
			// clocks themselves.
			if snap, ok := m.accountState.Snapshot(id); ok && snap.Cooldown != nil &&
				snap.Cooldown.QuotaCooldownGeneration > item.QuotaCooldownGeneration {
				item.QuotaCooldownGeneration = snap.Cooldown.QuotaCooldownGeneration
				m.pool.Upsert(item)
				restoredItems[id] = item
			}
			m.accountState.SeedCooldown(id, *accountCooldownObservationFromItem(item), now)
		}
	}
	if restored > 0 {
		log.Printf("restored %d cooldown(s) from SQLite", restored)
	}
}

// clampRestoredCooldown bounds a restored rate_limit deadline to the same
// maximum used for a fresh rate-limit classification. Other kinds keep their
// persisted semantics (quota may legitimately wait until the next window).
func clampRestoredCooldown(until time.Time, kind, message string, now time.Time) time.Time {
	if !strings.EqualFold(strings.TrimSpace(kind), accounts.KindRateLimit) {
		return until
	}
	maxCooldown := accounts.MaxRateLimitCooldown
	if strings.Contains(message, "您的使用量已超出频率限制") && strings.Contains(message, "重置") {
		maxCooldown = 24 * time.Hour
	}
	limit := now.Add(maxCooldown)
	if until.After(limit) {
		return limit
	}
	return until
}

func laterCooldownTime(a, b time.Time) time.Time {
	if a.IsZero() {
		return b
	}
	if b.IsZero() || a.After(b) {
		return a
	}
	return b
}

func (m *Manager) Start(ctx context.Context) error {
	accounts, err := m.store.List(ctx)
	if err != nil {
		return err
	}
	m.seedAccountStates(ctx, accounts)
	for _, account := range accounts {
		if !account.Enabled {
			continue
		}
		if err := m.startAccountWithRecovery(ctx, account); err != nil {
			log.Printf("account %s initial start failed: %v", account.ID, err)
		}
	}
	// After registration so there is an item to restore into.
	m.restoreCooldowns(ctx)
	return nil
}

func (m *Manager) Pool() *Pool         { return m.pool }
func (m *Manager) Store() AccountStore { return m.store }

func (m *Manager) ProxyAPIKey() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.config.ProxyAPIKey
}

// SetProviders wires optional in-process account probers (WorkBuddy, etc.).
func (m *Manager) SetProviders(registry *providers.Registry) {
	if m == nil {
		return
	}
	m.providers = registry
}

// SetCatalogHealth wires the shared per-provider catalog health recorder so L0
// refresh outcomes surface on /api/model-catalog.
func (m *Manager) SetCatalogHealth(health CatalogHealthRecorder) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.catalogHealthRecorder = health
	m.mu.Unlock()
}

// SetWorkBuddy wires Phase N check-in / keepalive without a second scheduler package.
func (m *Manager) SetWorkBuddy(ops WorkBuddyMaintainer) {
	if m == nil {
		return
	}
	m.workbuddy = ops
}

func (m *Manager) Close() error {
	// Stop accepting observer updates under the same lock the enqueues use,
	// then signal the drainer to drain the remainder and exit. Setting
	// persistClosed under persistMu guarantees no observer can enqueue after
	// this point — there is no channel to close, so the old "send on closed
	// channel" panic cannot occur. Closing persistCloseCh unblocks a drainer
	// that is backed off retrying a stuck DB: runCtx is only canceled after
	// the drainer has exited (below), so without persistCloseCh the retry
	// loop would block Close forever on a persistent DB outage.
	m.persistMu.Lock()
	if !m.persistClosed {
		m.persistClosed = true
		close(m.persistCloseCh)
	}
	m.persistCond.Broadcast()
	m.persistMu.Unlock()
	m.persistDone.Wait()
	m.mu.Lock()
	m.bgClosed = true
	m.cancel()
	m.mu.Unlock()
	m.watchWG.Wait()
	m.bgWG.Wait()
	m.recoverDone.Wait()
	m.quotaAfterUseDone.Wait()
	m.mu.Lock()
	processes := make([]ManagedProcess, 0, len(m.processes))
	for _, process := range m.processes {
		processes = append(processes, process)
	}
	m.processes = map[string]ManagedProcess{}
	m.ports = map[string]int{}
	m.usedPorts = map[int]string{}
	m.freePorts = nil
	m.mu.Unlock()
	var joined error
	for _, process := range processes {
		joined = errors.Join(joined, process.Stop())
	}
	return joined
}

// goBackground runs fn on a goroutine owned by the Manager lifecycle. Tasks
// admitted before Close are waited for by Close; tasks arriving after Close
// are dropped instead of starting against a closing store. It reports whether
// the task was admitted, so a caller that owns a single-flight flag can clear
// it again when the task never started.
func (m *Manager) goBackground(fn func()) bool {
	if m == nil || fn == nil {
		return false
	}
	m.mu.Lock()
	if m.bgClosed {
		m.mu.Unlock()
		return false
	}
	m.bgWG.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.bgWG.Done()
		fn()
	}()
	return true
}

const persistRetryBackoff = 500 * time.Millisecond

func (m *Manager) TestProcess(id string) ManagedProcess {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.processes[id]
}

func (m *Manager) TestProcessCount() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.processes)
}

func (m *Manager) TestRecovering(id string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.recovering[id]
}

// TestSetRecoverUnwindHook installs a hook run when a recovery goroutine
// starts unwinding, before it clears the recovering guard. Tests only.
func (m *Manager) TestSetRecoverUnwindHook(hook func(id string)) {
	m.mu.Lock()
	m.recoverUnwindHook = hook
	m.mu.Unlock()
}

// TestRecoverPending reports whether a failure is queued behind an active recovery.
func (m *Manager) TestRecoverPending(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.recoverPending[id]
	return ok
}

func (m *Manager) TestRestartDelay(level int) time.Duration {
	return m.restartDelay(level)
}

func (m *Manager) TestPersistDirtyLen() int {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	return len(m.persistDirty)
}

func (m *Manager) TestPersistSnapshot(id string) (item Item, version uint64, ok bool) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	item, ok = m.persistDirty[id]
	version = m.persistedVersions[id]
	return item, version, ok
}

func PersistRetryBackoff() time.Duration { return persistRetryBackoff }

func (m *Manager) TestCheckinOptedIn(ctx context.Context, now time.Time, scheduledTime string, retryDue bool) {
	m.checkinOptedIn(ctx, now, scheduledTime, retryDue)
}

func (m *Manager) TestRestoreCooldowns(ctx context.Context) {
	m.restoreCooldowns(ctx)
}

func (m *Manager) TestRestoreCooldownsAt(ctx context.Context, now time.Time) {
	m.restoreCooldownsAt(ctx, now)
}

func (m *Manager) TestStartAccount(ctx context.Context, account Account) error {
	return m.startAccount(ctx, account)
}
