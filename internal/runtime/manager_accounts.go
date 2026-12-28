package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	proxyutil "github.com/caigee-cmd/cli2api/internal/proxy"
)

// fillAccountProxyView publishes the saved override separately from the
// provider proxy it inherits. The edit form must not display the inherited
// value as if the account had saved it.
func fillAccountProxyView(view *AccountView, account Account) {
	view.ProxyURL = proxyutil.Redact(account.StoredProxyURL)
	if strings.TrimSpace(account.StoredProxyURL) == "" {
		view.InheritedProxyURL = proxyutil.Redact(account.ProxyURL)
	}
}

// accountScheduleOpen mirrors pool itemScheduleOpen so console ready matches
// chat routing (outside the daily window is not ready).
func accountScheduleOpen(account Account, now time.Time) bool {
	return accounts.ScheduleAvailableAt(accounts.AvailabilitySchedule{
		Start: account.AvailableStart, End: account.AvailableEnd,
		Timezone: account.AvailableTimezone, Days: account.AvailableDays,
	}, now)
}

// Process start/stop/sync helpers used by control.Accounts. Persistence and
// enable/import order live in control; these methods only mutate processes and
// the live pool. They do not own Manager.mu, persist channels, or SQLite writes
// except the console view reads.

func (m *Manager) StartAccount(ctx context.Context, account Account) error {
	return m.startAccountWithRecovery(ctx, account)
}

func (m *Manager) StopAccount(id string) error {
	return m.stopAccount(id)
}

func (m *Manager) RemoveAccount(id string) error {
	// Stop any live worker before deleting its HOME: on Windows a running
	// process keeps files locked, and even on Unix an orphaned worker would
	// keep serving an account that no longer exists.
	if err := m.stopAccount(id); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.restarts, id)
	delete(m.restartBackoff, id)
	// Watchdog state must not outlive the account: a deleted worker never gets
	// another probe to clear these, so the maps would grow with every removal.
	delete(m.healthFailures, id)
	delete(m.checkinEpoch, id)
	delete(m.reconcileAt, id)
	delete(m.inProcessRecovery, id)
	delete(m.recoverPending, id)
	delete(m.startEpoch, id)
	delete(m.checkinCommitMu, id)
	m.mu.Unlock()
	m.poolObsMu.Lock()
	delete(m.poolObsVersions, id)
	delete(m.poolRequestSuppress, id)
	m.poolObsMu.Unlock()
	if m.accountState != nil {
		m.accountState.Forget(id)
	}
	// Catalog bookkeeping lives under catalogMu, not m.mu.
	m.forgetCatalogState(id)
	runtimeDir := filepath.Join(m.config.DataDir, "runtime", id)
	if err := os.RemoveAll(runtimeDir); err != nil {
		return fmt.Errorf("remove account runtime: %w", err)
	}
	return nil
}

func (m *Manager) SyncAccount(ctx context.Context, before, after Account) error {
	// Request sanitization applies per request, so sync it into the pool
	// without restarting anything.
	if before.NoCooldown != after.NoCooldown {
		m.pool.SetNoCooldown(after.ID, after.NoCooldown)
	}
	if before.AvailableStart != after.AvailableStart || before.AvailableEnd != after.AvailableEnd ||
		before.AvailableTimezone != after.AvailableTimezone || before.AvailableDays != after.AvailableDays {
		m.pool.SetAvailableWindow(after.ID, accounts.AvailabilitySchedule{
			Start: after.AvailableStart, End: after.AvailableEnd,
			Timezone: after.AvailableTimezone, Days: after.AvailableDays,
		})
	}
	if before.Priority != after.Priority {
		m.pool.SetWeight(after.ID, after.Priority)
	}
	if !sameFloorValue(before.CreditFloor, after.CreditFloor) {
		m.pool.SetCreditFloor(after.ID, after.CreditFloor)
	}
	if !samePercentFloor(before.PercentFloor, after.PercentFloor) {
		m.pool.SetPercentFloor(after.ID, after.PercentFloor)
	}
	if !sameModelRouting(before, after) {
		m.pool.SetModelRouting(after.ID, after.EnabledModels, after.ModelsRestricted)
	}
	if before.Enabled && !after.Enabled {
		return m.stopAccount(after.ID)
	}
	if !before.Enabled && after.Enabled {
		return m.startAccountWithRecovery(ctx, after)
	}
	if before.Enabled && after.Enabled && before.ProxyURL != after.ProxyURL {
		descriptor, _, resolveErr := providers.Resolve(after.Provider, after.ProviderRegion)
		// Restart only accounts that actually run a child-process worker.
		// Qoder's registry Runtime is child_process, but qoder-pat-v1 accounts
		// are in-process — stopping them would drop pool state for a worker
		// that does not exist. Legacy qoder-native-v1 still needs a restart so
		// the daemon picks up the new proxy env.
		if resolveErr == nil && descriptor.Runtime == providers.RuntimeChildProcess {
			worker := m.workerRuntimeFor(after.Provider)
			if worker == nil || !m.accountUsesInProcessCredential(ctx, after.ID, worker) {
				if err := m.stopAccount(after.ID); err != nil {
					return err
				}
				return m.startAccountWithRecovery(ctx, after)
			}
		}
	}
	if before.Enabled && after.Enabled && before.MaxInFlight != after.MaxInFlight {
		descriptor, _, resolveErr := providers.Resolve(after.Provider, after.ProviderRegion)
		// Child-process workers must restart so the daemon sees the new cap.
		// In-process / PAT accounts only need the pool item updated — stop would
		// drop cooldown and sticky-relevant state for a process that does not exist.
		if resolveErr == nil && descriptor.Runtime == providers.RuntimeChildProcess {
			worker := m.workerRuntimeFor(after.Provider)
			if worker == nil || !m.accountUsesInProcessCredential(ctx, after.ID, worker) {
				if err := m.stopAccount(after.ID); err != nil {
					return err
				}
				return m.startAccountWithRecovery(ctx, after)
			}
		}
		if item, ok := m.pool.ByID(after.ID); ok {
			item.MaxInFlight = after.MaxInFlight
			m.pool.Upsert(item)
		}
		return nil
	}
	return nil
}

func (m *Manager) Create(ctx context.Context, input CreateAccount) (Account, error) {
	account, err := m.store.Create(ctx, input)
	if err != nil {
		return Account{}, err
	}
	if account.Enabled {
		if err := m.startAccountWithRecovery(ctx, account); err != nil {
			return account, err
		}
	}
	return account, nil
}

// sameFloorValue compares two optional floor overrides; nil means "inherit",
// so nil and an explicit 0 are different values.
func sameFloorValue(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// samePercentFloor compares two optional percent-floor overrides.
func samePercentFloor(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameModelRouting(before, after Account) bool {
	if before.ModelsRestricted != after.ModelsRestricted || len(before.EnabledModels) != len(after.EnabledModels) {
		return false
	}
	for i := range before.EnabledModels {
		if before.EnabledModels[i] != after.EnabledModels[i] {
			return false
		}
	}
	return true
}

func (m *Manager) Update(ctx context.Context, id string, input UpdateAccount) error {
	before, err := m.store.Get(ctx, id)
	if err != nil {
		return err
	}
	if err := m.store.Update(ctx, id, input); err != nil {
		return err
	}
	after, err := m.store.Get(ctx, id)
	if err != nil {
		return err
	}
	return m.SyncAccount(ctx, before, after)
}

func (m *Manager) Delete(ctx context.Context, id string) error {
	if err := m.stopAccount(id); err != nil {
		return err
	}
	if err := m.store.Delete(ctx, id); err != nil {
		return err
	}
	return m.RemoveAccount(id)
}

func (m *Manager) Import(ctx context.Context, input ImportAccount) (Account, error) {
	account, err := m.store.Create(ctx, CreateAccount{
		AutoCheckin: input.AutoCheckin, CheckinTime: input.CheckinTime,
		Name: input.Name, Provider: input.Provider, Region: input.Region, Enabled: false,
		MaxInFlight: input.MaxInFlight, Priority: input.Priority, CreditFloor: input.CreditFloor, PercentFloor: input.PercentFloor, NoCooldown: input.NoCooldown,
		WorkBuddyAutoCheckin: input.WorkBuddyAutoCheckin,
		WorkBuddyCheckinTime: input.WorkBuddyCheckinTime, ProxyURL: input.ProxyURL,
	})
	if err != nil {
		return Account{}, err
	}
	if err := m.store.SaveCredential(ctx, account.ID, "native", input.Credential); err != nil {
		_ = m.store.Delete(ctx, account.ID)
		return Account{}, err
	}
	if input.Enabled {
		enabled := true
		if err := m.store.Update(ctx, account.ID, UpdateAccount{Enabled: &enabled}); err != nil {
			return Account{}, err
		}
		account, err = m.store.Get(ctx, account.ID)
		if err != nil {
			return Account{}, err
		}
		if err := m.startAccountWithRecovery(ctx, account); err != nil {
			return account, err
		}
	}
	return m.store.Get(ctx, account.ID)
}

// RefreshAccount re-probes one account's health, quota, and model catalog.
// forceQuota bypasses the worker's own quota cache, matching the console's
// "Refresh credits" button. It refreshes only the requested account, so a
func (m *Manager) AccountView(ctx context.Context, id string) (AccountView, error) {
	if m == nil || m.store == nil {
		return AccountView{}, fmt.Errorf("account manager not ready")
	}
	account, err := m.store.Get(ctx, id)
	if err != nil {
		return AccountView{}, err
	}
	view := AccountView{Account: account, Quota: account.Quota}
	fillAccountProxyView(&view, account)
	m.markQuotaSupported(&view)
	now := time.Now()
	if item, ok := m.pool.ByID(account.ID); ok {
		view.Ready = (item.Ready == nil || *item.Ready) && accountScheduleOpen(account, now)
		view.Hot = item.Hot != nil && *item.Hot
		view.InFlight = item.InFlight
		if !item.InFlightSince.IsZero() {
			view.InFlightSince = item.InFlightSince.UTC().Format(time.RFC3339)
		}
		view.Restarts = item.Restarts
		view.RuntimeState = item.RuntimeState
		view.RestartBackoffLevel = item.RestartBackoffLevel
		if !item.NextRestartAt.IsZero() && now.Before(item.NextRestartAt) {
			view.NextRestartAt = item.NextRestartAt.UTC().Format(time.RFC3339)
		}
		if item.Quota != nil {
			view.Quota = item.Quota
		}
		fillCooldownView(&view, item)
		if view.LastError == "" {
			view.LastError = item.LastError
		}
		if view.LastErrorKind == "" {
			view.LastErrorKind = item.LastKind
		}
	}
	m.markOverageWritable(ctx, &view)
	reconcileExpiredCooldown(&view, now)
	return view, nil
}

func (m *Manager) Accounts(ctx context.Context) ([]AccountView, error) {
	stored, err := m.store.List(ctx)
	if err != nil {
		return nil, err
	}
	var poolIndex map[string]ConsoleSlot
	if m.pool != nil {
		poolIndex = m.pool.ConsoleSlots()
	}
	now := time.Now()
	views := make([]AccountView, 0, len(stored))
	for _, account := range stored {
		view := AccountView{Account: account, Quota: account.Quota}
		fillAccountProxyView(&view, account)
		m.markQuotaSupported(&view)
		if slot, ok := poolIndex[account.ID]; ok {
			view.Ready = (slot.Ready == nil || *slot.Ready) && accountScheduleOpen(account, now)
			view.Hot = slot.Hot != nil && *slot.Hot
			view.InFlight = slot.InFlight
			if !slot.InFlightSince.IsZero() {
				view.InFlightSince = slot.InFlightSince.UTC().Format(time.RFC3339)
			}
			view.Restarts = slot.Restarts
			view.RuntimeState = slot.RuntimeState
			view.RestartBackoffLevel = slot.RestartBackoffLevel
			if !slot.NextRestartAt.IsZero() && now.Before(slot.NextRestartAt) {
				view.NextRestartAt = slot.NextRestartAt.UTC().Format(time.RFC3339)
			}
			if slot.Quota != nil {
				view.Quota = slot.Quota
			}
			fillCooldownView(&view, Item{
				DownUntil:              slot.DownUntil,
				UpstreamDownUntil:      slot.UpstreamDownUntil,
				GatewayDownUntil:       slot.GatewayDownUntil,
				ModelDownUntil:         slot.ModelDownUntil,
				ModelUpstreamDownUntil: slot.ModelUpstreamDownUntil,
				ModelGatewayDownUntil:  slot.ModelGatewayDownUntil,
			})
			if view.LastError == "" {
				view.LastError = slot.LastError
			}
			if view.LastErrorKind == "" {
				view.LastErrorKind = slot.LastKind
			}
		}
		// List path must stay cheap. Only apply the AuthType fast-path here;
		// full credential probes stay on AccountView. /api/live no longer
		// uses this path.
		m.markOverageWritableLite(&view)
		reconcileExpiredCooldown(&view, now)
		views = append(views, view)
	}
	return views, nil
}

// ClearCooldown resets the live pool cooldown for one account. An empty model
// clears the account-wide cooldown and every model cooldown. The pool observer
// persists the change and publishes the account event.
func (m *Manager) ClearCooldown(_ context.Context, id, model string) error {
	if m == nil || m.pool == nil {
		return fmt.Errorf("account manager not ready")
	}
	release := m.suppressPoolRequestOutcomes(id)
	defer release()
	cleared := m.pool.ClearCooldown(id, model)
	if !cleared {
		return fmt.Errorf("account %s is not running", id)
	}
	return nil
}

// markQuotaSupported publishes a provider's native quota capability. A nil
// value means unknown; false is reserved for adapters that explicitly have no
// quota endpoint, so the console can show an honest unavailable state.
func (m *Manager) markQuotaSupported(view *AccountView) {
	if view == nil || m == nil || m.providers == nil {
		return
	}
	adapter, ok := m.providers.Get(view.Provider)
	if !ok || adapter.Prober == nil {
		return
	}
	supported := providers.QuotaSupported(adapter.Prober)
	view.QuotaSupported = &supported
}

// markOverageWritableLite sets OverageWritable from AuthType alone. Safe for
// list/live paths because it never opens a credential blob.
func (m *Manager) markOverageWritableLite(view *AccountView) {
	if view == nil || view.Provider != "kiro" {
		return
	}
	auth := strings.ToLower(strings.TrimSpace(view.AuthType))
	if auth == "api_key" || auth == "apikey" {
		writable := false
		view.OverageWritable = &writable
	}
}

// markOverageWritable tells the console whether the Kiro switch can be
// written. The check may read the stored credential — call it from
// AccountView, not from the list path.
func (m *Manager) markOverageWritable(ctx context.Context, view *AccountView) {
	if m == nil || view == nil || view.Provider != "kiro" || m.providers == nil {
		return
	}
	adapter, ok := m.providers.Get(view.Provider)
	if !ok || adapter.Overage == nil {
		return
	}
	m.markOverageWritableLite(view)
	if view.OverageWritable != nil {
		return
	}
	writable := adapter.Overage.CanSetOverage(ctx, view.ID)
	view.OverageWritable = &writable
}

// reconcileExpiredCooldown keeps the console projection honest when a
// persisted "cooling" status outlives its deadline. The status column is only
// rewritten when pool state changes; a cooldown that simply expires leaves the
// cached status and its last error behind. The deadline (and any live pool
// cooldown) is authoritative, so derive the displayed status at read time.
func reconcileExpiredCooldown(view *AccountView, now time.Time) {
	if view == nil || view.Status != "cooling" {
		return
	}
	if view.CooldownUntil != nil && now.Before(*view.CooldownUntil) {
		return
	}
	if view.DownUntil != "" {
		if until, err := time.Parse(time.RFC3339, view.DownUntil); err == nil && now.Before(until) {
			return
		}
	}
	view.Status = "ready"
	view.CooldownUntil = nil
	view.LastError = ""
	view.LastErrorKind = ""
}

func fillCooldownView(view *AccountView, item Item) {
	if view == nil {
		return
	}
	now := time.Now()
	view.ModelCooldowns = activeModelCooldowns(item.ModelDownUntil)
	view.ModelCooldownSources = activeModelCooldownSources(item)
	if !item.UpstreamDownUntil.IsZero() && now.Before(item.UpstreamDownUntil) {
		view.UpstreamDownUntil = item.UpstreamDownUntil.UTC().Format(time.RFC3339)
	}
	if !item.GatewayDownUntil.IsZero() && now.Before(item.GatewayDownUntil) {
		view.GatewayDownUntil = item.GatewayDownUntil.UTC().Format(time.RFC3339)
	}
	if !item.DownUntil.IsZero() && now.Before(item.DownUntil) {
		view.DownUntil = item.DownUntil.UTC().Format(time.RFC3339)
	} else if view.UpstreamDownUntil != "" || view.GatewayDownUntil != "" {
		// Prefer the later split clock when DownUntil was not synced.
		view.DownUntil = laterRFC3339(view.UpstreamDownUntil, view.GatewayDownUntil)
	}
}

func laterRFC3339(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	ta, errA := time.Parse(time.RFC3339, a)
	tb, errB := time.Parse(time.RFC3339, b)
	if errA != nil {
		return b
	}
	if errB != nil || ta.After(tb) {
		return a
	}
	return b
}

func activeModelCooldowns(cooldowns map[string]time.Time) map[string]string {
	if len(cooldowns) == 0 {
		return nil
	}
	now := time.Now()
	active := make(map[string]string, len(cooldowns))
	for model, until := range cooldowns {
		if now.Before(until) {
			active[model] = until.UTC().Format(time.RFC3339)
		}
	}
	if len(active) == 0 {
		return nil
	}
	return active
}

func activeModelCooldownSources(item Item) map[string]string {
	now := time.Now()
	models := map[string]struct{}{}
	for model := range item.ModelUpstreamDownUntil {
		models[model] = struct{}{}
	}
	for model := range item.ModelGatewayDownUntil {
		models[model] = struct{}{}
	}
	if len(models) == 0 {
		return nil
	}
	out := make(map[string]string, len(models))
	for model := range models {
		var up, gw time.Time
		if item.ModelUpstreamDownUntil != nil {
			up = item.ModelUpstreamDownUntil[model]
		}
		if item.ModelGatewayDownUntil != nil {
			gw = item.ModelGatewayDownUntil[model]
		}
		upActive := !up.IsZero() && now.Before(up)
		gwActive := !gw.IsZero() && now.Before(gw)
		switch {
		case upActive && gwActive:
			if gw.After(up) {
				out[model] = CooldownSourceGateway
			} else {
				out[model] = CooldownSourceUpstream
			}
		case gwActive:
			out[model] = CooldownSourceGateway
		case upActive:
			out[model] = CooldownSourceUpstream
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
