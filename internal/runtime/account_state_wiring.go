package runtime

import (
	"context"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// AccountState returns the manager's per-account state machine. It is the
// single event-sourced view of quota, check-in, cooldown, health, catalog,
// worker lifecycle and request results.
func (m *Manager) AccountState() *AccountStateMachine {
	if m == nil {
		return nil
	}
	return m.accountState
}

// AccountSnapshot returns the immutable state snapshot for one account.
func (m *Manager) AccountSnapshot(accountID string) (AccountSnapshot, bool) {
	if m == nil || m.accountState == nil {
		return AccountSnapshot{}, false
	}
	return m.accountState.Snapshot(accountID)
}

// AccountSnapshots returns immutable state snapshots for every known account.
func (m *Manager) AccountSnapshots() []AccountSnapshot {
	if m == nil || m.accountState == nil {
		return nil
	}
	return m.accountState.Snapshots()
}

// SetAccountStateEventStore installs the optional durable state-version seam.
// NewManager adapts a *store.Store automatically; callers with a custom
// AccountStateEventStore can replace or install the seam explicitly.
func (m *Manager) SetAccountStateEventStore(store AccountStateEventStore) {
	if m == nil || m.accountState == nil {
		return
	}
	m.accountState.SetEventStore(store)
}

// seedAccountStates populates boot-time snapshots from persisted account
// facts and restores the latest durable snapshot/version from the optional
// state-event store. Store reads happen outside every Manager lock.
func (m *Manager) seedAccountStates(ctx context.Context, accounts []Account) {
	if m == nil || m.accountState == nil {
		return
	}
	sink := m.accountState.EventStore()
	loader, _ := sink.(AccountStateEventLoader)
	for _, account := range accounts {
		m.accountState.SeedAccount(account)
		if sink == nil {
			continue
		}
		restored := false
		if loader != nil {
			if record, found, err := loader.LatestAccountStateEvent(ctx, account.ID); err == nil && found {
				restored = m.accountState.RestoreStateEvent(record)
			}
		}
		if !restored {
			if version, err := sink.LatestAccountStateVersion(ctx, account.ID); err == nil && version > 0 {
				m.accountState.RestoreStateVersion(account.ID, version)
			}
		}
		if account.CooldownUntil == nil {
			// Cooldown rows are restored after accounts start. Do not let a
			// stale request snapshot resurrect a cooldown the account row has
			// already cleared.
			m.accountState.SeedCooldown(account.ID, AccountCooldownObservation{}, account.UpdatedAt)
		}
	}
}

func (m *Manager) nextAccountObservation(accountID string, kind AccountEventKind) uint64 {
	if m == nil || m.accountState == nil {
		return 0
	}
	return m.accountState.BeginObservation(accountID, kind)
}

func (m *Manager) currentStartEpoch(accountID string) uint64 {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.startEpoch[accountID]
}

// nextStartEpoch returns a fresh run generation that is strictly greater than
// both the in-memory Manager epoch and the durable AccountStateMachine epoch.
// Without the durable floor, a process restart would start at epoch 1 and its
// worker lifecycle events would be rejected by a restored epoch > 1.
func (m *Manager) nextStartEpoch(accountID string) uint64 {
	var stateEpoch uint64
	if m != nil && m.accountState != nil {
		stateEpoch = m.accountState.CurrentEpoch(accountID)
	}
	if m == nil {
		return stateEpoch + 1
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.startEpoch[accountID] + 1
	if stateEpoch >= next {
		next = stateEpoch + 1
	}
	if m.startEpoch == nil {
		m.startEpoch = map[string]uint64{}
	}
	m.startEpoch[accountID] = next
	return next
}

// RecordRequestResult models one request outcome as an AccountEvent and
// projects it into the routing pool (MarkOK / MarkClassified). The pool stays
// the authority for cooldown math; its observer records the resulting cooldown
// image back into the state machine as an AccountEventCooldown. The short
// suppression window prevents that observer from recording a duplicate
// request event for the same outcome.
func (m *Manager) RecordRequestResult(ctx context.Context, accountID string, result AccountRequestResult) (AccountSnapshot, bool) {
	if m == nil || m.accountState == nil {
		return AccountSnapshot{}, false
	}
	request := result
	event := AccountEvent{
		AccountID: accountID,
		Kind:      AccountEventRequest,
		Source:    AccountEventSourceRequest,
		Request:   &request,
	}
	snapshot, accepted := m.accountState.Apply(ctx, event)
	if !accepted || m.pool == nil {
		return snapshot, accepted
	}
	release := m.suppressPoolRequestOutcomes(accountID)
	defer release()
	if result.Success {
		m.pool.MarkOK(accountID, result.Model)
	} else if strings.TrimSpace(result.Kind) != "" {
		m.pool.MarkClassified(accountID, Classified{
			Kind:       result.Kind,
			Status:     result.Status,
			Cooldown:   result.Cooldown,
			Code:       result.Code,
			Type:       result.Type,
			Message:    result.Message,
			RetryAfter: result.RetryAfter,
			Model:      result.Model,
			Source:     result.Source,
			Hard:       result.Hard,
		})
	}
	if latest, ok := m.accountState.Snapshot(accountID); ok {
		return latest, true
	}
	return snapshot, accepted
}

// projectAccountSnapshot is the single Pool projection path: the routing pool
// only consumes immutable AccountSnapshot facets emitted by the state machine.
func (m *Manager) projectAccountSnapshot(snapshot AccountSnapshot, event AccountEvent) {
	if m == nil || m.pool == nil {
		return
	}
	id := snapshot.AccountID
	switch event.Kind {
	case AccountEventQuota:
		if snapshot.Quota == nil || snapshot.Quota.Snapshot == nil {
			return
		}
		if m.forceReady(id) {
			m.pool.MergeQuota(id, nil)
			return
		}
		m.pool.MergeQuota(id, snapshot.Quota.Snapshot)
	case AccountEventHealth:
		h := snapshot.Health
		if h == nil {
			return
		}
		m.pool.MergeHealth(id, h.Ready, h.Hot, h.InFlight, h.Restarts, h.LastError)
	case AccountEventWorker:
		w := snapshot.Worker
		if w == nil {
			return
		}
		// Only recovery-owned states mutate the pool here. start/stop events
		// are recorded in the snapshot; their pool registration is already
		// carried by Upsert (which preserves carried-forward health/backoff).
		switch w.State {
		case "dead", "disabled", "stopped":
			m.pool.SetRuntimeState(id, w.State, w.NextRestartAt, w.BackoffLevel, w.LastError)
		}
	case AccountEventCatalog:
		c := snapshot.Catalog
		if c == nil {
			return
		}
		m.pool.MergeCatalog(id, c.Models, c.ClientVersion, c.VersionChannel)
		m.pool.MergeNativeModels(id, providers.NativeModelMap(c.Models))
	}
}

// observePoolState feeds the pool's immutable observer snapshot into the
// state machine as an AccountEventCooldown. Pool StateVersion is process-local,
// so it fences observer delivery order here rather than crossing restarts; the
// state machine's own facet fences are reserved for durable observation
// versions.
func (m *Manager) observePoolState(item Item) {
	if m == nil || m.accountState == nil || strings.TrimSpace(item.ID) == "" {
		return
	}
	if !m.acceptPoolObservationVersion(item.ID, item.StateVersion) {
		return
	}
	previous, _ := m.accountState.Snapshot(item.ID)
	source := AccountEventSourcePool
	var observedAt time.Time
	if quotaSource, at, ok := quotaRecoveryCooldownSource(previous, item); ok {
		source = quotaSource
		observedAt = at
	}
	m.accountState.Apply(context.Background(), AccountEvent{
		AccountID:  item.ID,
		Kind:       AccountEventCooldown,
		Source:     source,
		ObservedAt: observedAt,
		Cooldown:   accountCooldownObservationFromItem(item),
	})
	if m.poolRequestOutcomeSuppressed(item.ID) {
		return
	}
	// Executor paths mutate the Pool directly (MarkClassified/MarkOK), so the
	// observer is the only runtime seam that sees those request outcomes. Feed
	// the inferred outcome through the same state machine after the cooldown
	// facet has been reduced, preserving the authoritative pool cooldown image
	// inside the durable request event snapshot.
	if observation, ok := requestObservationFromPoolTransition(previous, item, time.Now()); ok {
		m.accountState.Apply(context.Background(), AccountEvent{
			AccountID: item.ID,
			Kind:      AccountEventRequest,
			Source:    AccountEventSourcePool,
			Request:   &observation,
		})
	}
}

func (m *Manager) acceptPoolObservationVersion(accountID string, version uint64) bool {
	if version == 0 {
		return true
	}
	m.poolObsMu.Lock()
	defer m.poolObsMu.Unlock()
	if m.poolObsVersions == nil {
		m.poolObsVersions = map[string]uint64{}
	}
	if last, ok := m.poolObsVersions[accountID]; ok && version <= last {
		return false
	}
	m.poolObsVersions[accountID] = version
	return true
}

func (m *Manager) suppressPoolRequestOutcomes(accountID string) func() {
	accountID = strings.TrimSpace(accountID)
	if m == nil || accountID == "" {
		return func() {}
	}
	m.poolObsMu.Lock()
	if m.poolRequestSuppress == nil {
		m.poolRequestSuppress = map[string]int{}
	}
	m.poolRequestSuppress[accountID]++
	m.poolObsMu.Unlock()
	return func() {
		m.poolObsMu.Lock()
		if n := m.poolRequestSuppress[accountID]; n <= 1 {
			delete(m.poolRequestSuppress, accountID)
		} else {
			m.poolRequestSuppress[accountID] = n - 1
		}
		m.poolObsMu.Unlock()
	}
}

func (m *Manager) poolRequestOutcomeSuppressed(accountID string) bool {
	m.poolObsMu.Lock()
	defer m.poolObsMu.Unlock()
	return m.poolRequestSuppress[accountID] > 0
}

func quotaRecoveryCooldownSource(previous AccountSnapshot, item Item) (string, time.Time, bool) {
	if previous.Quota == nil || previous.Cooldown == nil || previous.Quota.CooldownGeneration == 0 {
		return "", time.Time{}, false
	}
	if previous.Quota.CooldownGeneration != item.QuotaCooldownGeneration {
		return "", time.Time{}, false
	}
	if !isQuotaObservationSource(previous.Source) {
		return "", time.Time{}, false
	}
	// Quota recovery clears only the upstream quota clock. A still-active
	// gateway clock is expected and does not change the attribution.
	if !item.UpstreamDownUntil.IsZero() {
		return "", time.Time{}, false
	}
	hadQuotaClock := !previous.Cooldown.UpstreamDownUntil.IsZero() ||
		previous.Cooldown.UpstreamKind == accounts.KindQuota || previous.Cooldown.LastKind == accounts.KindQuota
	if !hadQuotaClock {
		return "", time.Time{}, false
	}
	return previous.Source, previous.ObservedAt, true
}

func isQuotaObservationSource(source string) bool {
	switch strings.TrimSpace(source) {
	case AccountEventSourceProber, AccountEventSourceWorker, AccountEventSourceForced, AccountEventSourceQuota:
		return true
	default:
		return false
	}
}

func requestObservationFromPoolTransition(previous AccountSnapshot, item Item, now time.Time) (AccountRequestObservation, bool) {
	if observation, ok := newlyActiveModelFailure(previous.Cooldown, item, now); ok {
		return observation, true
	}
	if observation, ok := newlyActiveAccountFailure(previous.Cooldown, item, now); ok {
		return observation, true
	}
	if model := clearedModelCooldown(previous.Cooldown, item, now); model != "" {
		return AccountRequestObservation{Model: model, Source: AccountEventSourcePool, Success: true}, true
	}
	if previous.Cooldown != nil {
		if cleared := clearedAccountFailure(previous.Cooldown, item); cleared != "" {
			return AccountRequestObservation{Kind: cleared, Source: AccountEventSourcePool, Success: true}, true
		}
		if previousCooldownWasActive(previous.Cooldown, now) &&
			strings.TrimSpace(item.LastError) == "" && strings.TrimSpace(item.LastKind) == "" &&
			!hasActivePoolCooldown(item, now) {
			return AccountRequestObservation{Source: AccountEventSourcePool, Success: true}, true
		}
	}
	if strings.TrimSpace(item.LastError) != "" && strings.TrimSpace(item.LastKind) == "" &&
		!hasActivePoolCooldown(item, now) {
		previousError := ""
		if previous.Cooldown != nil {
			previousError = previous.Cooldown.LastError
		}
		if item.LastError != previousError {
			return AccountRequestObservation{
				Kind: accounts.KindInvalidRequest, Source: AccountEventSourcePool,
				Message: item.LastError, Success: false,
			}, true
		}
	}
	return AccountRequestObservation{}, false
}

func newlyActiveModelFailure(previous *AccountCooldownState, item Item, now time.Time) (AccountRequestObservation, bool) {
	model := ""
	until := time.Time{}
	allModels := map[string]struct{}{}
	for key := range item.ModelDownUntil {
		allModels[key] = struct{}{}
	}
	for key := range item.ModelUpstreamDownUntil {
		allModels[key] = struct{}{}
	}
	for key := range item.ModelGatewayDownUntil {
		allModels[key] = struct{}{}
	}
	for key := range allModels {
		current := modelCooldownUntil(item, key)
		if !current.After(now) {
			continue
		}
		if previousModelCooldownUntil(previous, key).Equal(current) {
			continue
		}
		if current.After(until) {
			model = key
			until = current
		}
	}
	if model == "" {
		return AccountRequestObservation{}, false
	}
	kind := ""
	if item.ModelLastKind != nil {
		kind = item.ModelLastKind[model]
	}
	if kind == "" {
		kind = item.LastKind
	}
	if kind == "" {
		kind = accounts.KindUnavailable
	}
	return AccountRequestObservation{
		Model: model, Kind: kind, Source: poolCooldownSource(item, model, now),
		Message: item.LastError, Cooldown: until.Sub(now), Success: false,
	}, true
}

func newlyActiveAccountFailure(previous *AccountCooldownState, item Item, now time.Time) (AccountRequestObservation, bool) {
	current := laterAccountCooldown(item)
	if !current.After(now) {
		return AccountRequestObservation{}, false
	}
	if previousAccountCooldown(previous).Equal(current) {
		return AccountRequestObservation{}, false
	}
	kind := strings.TrimSpace(item.LastKind)
	if kind == "" {
		kind = strings.TrimSpace(item.UpstreamKind)
	}
	if kind == "" {
		kind = strings.TrimSpace(item.GatewayKind)
	}
	if kind == "" {
		return AccountRequestObservation{}, false
	}
	return AccountRequestObservation{
		Kind: kind, Source: poolCooldownSource(item, "", now), Message: item.LastError,
		Cooldown: current.Sub(now), Success: false,
	}, true
}

func clearedAccountFailure(previous *AccountCooldownState, item Item) string {
	if previous == nil {
		return ""
	}
	before := previousAccountCooldown(previous)
	if !before.IsZero() && laterAccountCooldown(item).Before(before) {
		return firstNonEmptyString(previous.LastKind, previous.UpstreamKind, previous.GatewayKind)
	}
	return ""
}

func previousModelCooldownUntil(previous *AccountCooldownState, model string) time.Time {
	if previous == nil {
		return time.Time{}
	}
	return laterCooldownTime(previous.ModelDownUntil[model],
		laterCooldownTime(previous.ModelUpstreamDownUntil[model], previous.ModelGatewayDownUntil[model]))
}

func modelCooldownUntil(item Item, model string) time.Time {
	return laterCooldownTime(item.ModelDownUntil[model],
		laterCooldownTime(item.ModelUpstreamDownUntil[model], item.ModelGatewayDownUntil[model]))
}

func previousAccountCooldown(previous *AccountCooldownState) time.Time {
	if previous == nil {
		return time.Time{}
	}
	return laterCooldownTime(previous.DownUntil,
		laterCooldownTime(previous.UpstreamDownUntil, previous.GatewayDownUntil))
}

func laterAccountCooldown(item Item) time.Time {
	return laterCooldownTime(item.DownUntil,
		laterCooldownTime(item.UpstreamDownUntil, item.GatewayDownUntil))
}

func clearedModelCooldown(previous *AccountCooldownState, item Item, now time.Time) string {
	if previous == nil {
		return ""
	}
	models := map[string]time.Time{}
	for model, until := range previous.ModelDownUntil {
		models[model] = until
	}
	for model, until := range previous.ModelUpstreamDownUntil {
		if until.After(models[model]) {
			models[model] = until
		}
	}
	for model, until := range previous.ModelGatewayDownUntil {
		if until.After(models[model]) {
			models[model] = until
		}
	}
	for model, until := range models {
		if until.IsZero() || !until.After(now) {
			continue
		}
		if !modelCooldownActive(item, model, now) {
			return model
		}
	}
	return ""
}

func poolCooldownSource(item Item, model string, now time.Time) string {
	if model != "" {
		if until := item.ModelGatewayDownUntil[model]; until.After(now) {
			return accounts.CooldownSourceGateway
		}
		if until := item.ModelUpstreamDownUntil[model]; until.After(now) {
			return accounts.CooldownSourceUpstream
		}
		if until := item.ModelDownUntil[model]; until.After(now) {
			return accounts.CooldownSourceUpstream
		}
		return AccountEventSourcePool
	}
	if item.GatewayDownUntil.After(now) && !item.UpstreamDownUntil.After(now) {
		return accounts.CooldownSourceGateway
	}
	if item.UpstreamDownUntil.After(now) || item.DownUntil.After(now) {
		return accounts.CooldownSourceUpstream
	}
	return AccountEventSourcePool
}

func hasActivePoolCooldown(item Item, now time.Time) bool {
	if item.DownUntil.After(now) || item.UpstreamDownUntil.After(now) || item.GatewayDownUntil.After(now) {
		return true
	}
	for model := range item.ModelDownUntil {
		if modelCooldownActive(item, model, now) {
			return true
		}
	}
	return false
}

func modelCooldownActive(item Item, model string, now time.Time) bool {
	return item.ModelDownUntil[model].After(now) ||
		item.ModelUpstreamDownUntil[model].After(now) ||
		item.ModelGatewayDownUntil[model].After(now)
}

func previousCooldownWasActive(cooldown *AccountCooldownState, now time.Time) bool {
	if cooldown == nil {
		return false
	}
	if cooldown.DownUntil.After(now) || cooldown.UpstreamDownUntil.After(now) || cooldown.GatewayDownUntil.After(now) {
		return true
	}
	for _, until := range cooldown.ModelDownUntil {
		if until.After(now) {
			return true
		}
	}
	for _, until := range cooldown.ModelUpstreamDownUntil {
		if until.After(now) {
			return true
		}
	}
	for _, until := range cooldown.ModelGatewayDownUntil {
		if until.After(now) {
			return true
		}
	}
	return cooldown.LastError != "" || cooldown.LastKind != ""
}

func accountCooldownObservationFromItem(item Item) *AccountCooldownObservation {
	return &AccountCooldownObservation{
		DownUntil:               item.DownUntil,
		UpstreamDownUntil:       item.UpstreamDownUntil,
		GatewayDownUntil:        item.GatewayDownUntil,
		UpstreamKind:            item.UpstreamKind,
		GatewayKind:             item.GatewayKind,
		LastError:               item.LastError,
		LastKind:                item.LastKind,
		BackoffLevel:            item.BackoffLevel,
		ModelDownUntil:          cloneTimeMap(item.ModelDownUntil),
		ModelUpstreamDownUntil:  cloneTimeMap(item.ModelUpstreamDownUntil),
		ModelGatewayDownUntil:   cloneTimeMap(item.ModelGatewayDownUntil),
		ModelBackoff:            cloneIntMap(item.ModelBackoff),
		ModelLastKind:           cloneStringMap(item.ModelLastKind),
		QuotaCooldownGeneration: item.QuotaCooldownGeneration,
	}
}

// applyQuotaProjectionDirect is the fallback for managers assembled without
// NewManager (tests) where no state machine exists.
func (m *Manager) applyQuotaProjectionDirect(accountID string, quota *QuotaSnapshot) {
	if m == nil || m.pool == nil {
		return
	}
	if m.forceReady(accountID) {
		m.pool.MergeQuota(accountID, nil)
		return
	}
	m.pool.MergeQuota(accountID, cloneQuotaSnapshot(quota))
}

func (m *Manager) applyHealthObservation(ctx context.Context, accountID string, version uint64, obs AccountHealthObservation) {
	if m == nil {
		return
	}
	if m.accountState == nil {
		if m.pool != nil {
			m.pool.MergeHealth(accountID, obs.Ready, obs.Hot, obs.InFlight, obs.Restarts, obs.LastError)
		}
		return
	}
	m.accountState.Apply(ctx, AccountEvent{
		AccountID: accountID,
		Kind:      AccountEventHealth,
		Version:   version,
		Source:    AccountEventSourceProbe,
		Health:    &obs,
	})
}

func (m *Manager) applyWorkerObservation(ctx context.Context, accountID string, epoch uint64, obs AccountWorkerObservation) {
	if m == nil {
		return
	}
	if m.accountState != nil && epoch != 0 && epoch < m.accountState.CurrentEpoch(accountID) {
		return
	}
	if m.accountState == nil {
		if m.pool != nil {
			m.pool.SetRuntimeState(accountID, obs.State, obs.NextRestartAt, obs.BackoffLevel, obs.LastError)
		}
		return
	}
	m.accountState.Apply(ctx, AccountEvent{
		AccountID: accountID,
		Kind:      AccountEventWorker,
		Epoch:     epoch,
		Source:    AccountEventSourceWorker,
		Worker:    &obs,
	})
}

func (m *Manager) applyCatalogObservation(ctx context.Context, accountID string, version uint64, obs AccountCatalogObservation, observedAt time.Time) bool {
	if m == nil {
		return false
	}
	if m.accountState == nil {
		if m.pool != nil {
			m.pool.MergeCatalog(accountID, obs.Models, obs.ClientVersion, obs.VersionChannel)
			m.pool.MergeNativeModels(accountID, providers.NativeModelMap(obs.Models))
		}
		return true
	}
	_, accepted := m.accountState.Apply(ctx, AccountEvent{
		AccountID:  accountID,
		Kind:       AccountEventCatalog,
		Version:    version,
		ObservedAt: observedAt,
		Source:     AccountEventSourceCatalog,
		Catalog:    &obs,
	})
	return accepted
}

func (m *Manager) applyCheckinObservation(ctx context.Context, accountID string, kind AccountEventKind, version uint64, obs AccountCheckinObservation, observedAt time.Time) {
	if m == nil || m.accountState == nil {
		return
	}
	source := AccountEventSourceCheckin
	if kind == AccountEventCheckinStatus || strings.EqualFold(strings.TrimSpace(obs.Source), "upstream") {
		source = AccountEventSourceCheckinStatus
	}
	m.accountState.Apply(ctx, AccountEvent{
		AccountID:  accountID,
		Kind:       kind,
		Version:    version,
		ObservedAt: observedAt,
		Source:     source,
		Checkin:    &obs,
	})
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
