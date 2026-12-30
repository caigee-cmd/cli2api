package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Health/probe scheduling. Quota fetch failures must not flip Ready.
// Reads pool items and writes runtime/health via existing Merge/Set helpers.

func (m *Manager) RefreshAccount(ctx context.Context, id string, forceQuota bool) error {
	if m == nil || m.pool == nil {
		return fmt.Errorf("account manager not ready")
	}
	item, ok := m.pool.ByID(id)
	if ok {
		return m.refreshOne(ctx, item, forceQuota)
	}
	// Disabled accounts are deliberately kept out of the routing pool, so they
	// have no pool item to refresh. Refresh their health and quota straight
	// through the provider adapter instead of failing closed: the operator may
	// still want to inspect a disabled account's live status/credits. Nothing
	// is written back into the pool, so the account stays out of routing.
	account, err := m.store.Get(ctx, id)
	if err != nil {
		return err
	}
	if account.Enabled {
		return fmt.Errorf("account %s is not running", id)
	}
	return m.refreshDetached(ctx, account, forceQuota)
}

// DetachedRefreshError reports that a disabled account cannot be refreshed. It
// is returned when the provider has no in-process prober at all, or when the
// probe reports not-ready without an error (for example a legacy Qoder worker
// account that predates the PAT model and has no live worker). Such an account
// must be enabled first so a worker can be spawned before its status/quota can
// be read.
type DetachedRefreshError struct{ Provider string }

func (e *DetachedRefreshError) Error() string {
	provider := strings.TrimSpace(e.Provider)
	if provider == "" {
		provider = "this provider"
	}
	return fmt.Sprintf("account provider %q cannot be refreshed while disabled; enable it first", provider)
}

// refreshDetached refreshes one account that has no pool item (a disabled
// account). It probes the provider adapter directly and persists health/quota
// to the store, but never adds the account back into the routing pool.
//
// The probe must never change the account's status: a disabled account stays
// disabled even when its provider answers ready, because it is still absent
// from the routing pool. Only the health detail and quota are refreshed so the
// operator can inspect a disabled account's live credits.
func (m *Manager) refreshDetached(ctx context.Context, account Account, forceQuota bool) error {
	if m.providers == nil {
		return &DetachedRefreshError{Provider: account.Provider}
	}
	adapter, ok := m.providers.Get(account.Provider)
	if !ok || adapter.Prober == nil {
		return &DetachedRefreshError{Provider: account.Provider}
	}
	healthVersion := m.nextAccountObservation(account.ID, AccountEventHealth)
	health, err := adapter.Prober.Probe(ctx, account.ID)
	if errors.Is(err, providers.ErrProbeIncomplete) {
		return nil
	}
	if err != nil {
		// Persist the probe error for display, but never promote the disabled
		// account to error/login_required: a transient outage or a dead
		// credential on an account the operator deliberately disabled must not
		// make the card look like a routable account that needs attention.
		kind := KindUnavailable
		if providers.IsAuthFailure(err) {
			kind = KindAuth
		}
		m.applyHealthObservation(ctx, account.ID, healthVersion, AccountHealthObservation{
			LastError: err.Error(), Status: "error", Kind: kind,
		})
		_ = m.store.ObserveHealth(ctx, account.ID, "", err.Error(), kind)
		return fmt.Errorf("probe account %s: %w", account.ID, err)
	}
	kind := ""
	if health.LastError != "" && adapter.Classifier != nil {
		if classified := adapter.Classifier.Classify(0, health.LastError); classified.Kind != "" {
			kind = classified.Kind
		}
	}
	status := "ready"
	if !health.Ready && !health.Hot {
		status = "starting"
		if health.LastError != "" {
			status = "error"
		}
	} else if health.LastError != "" {
		status = "error"
	}
	m.applyHealthObservation(ctx, account.ID, healthVersion, AccountHealthObservation{
		Ready: health.Ready, Hot: health.Hot, InFlight: health.InFlight,
		LastError: health.LastError, Status: status, Kind: kind, UID: health.UID,
	})
	if err := m.store.ObserveHealth(ctx, account.ID, health.UID, health.LastError, kind); err != nil {
		return err
	}
	if !health.Ready && !health.Hot {
		// A provider that reports not-ready without an error (for example a
		// legacy Qoder worker account with no PAT and no live worker) gives us
		// nothing to refresh: there is no in-process prober to spawn the
		// missing worker while the account is disabled. Surface the typed error
		// so the console tells the operator to enable the account first instead
		// of silently reporting a successful refresh.
		if health.LastError == "" {
			return &DetachedRefreshError{Provider: account.Provider}
		}
		return nil
	}
	// Quota is fetched after readiness so an upstream quota outage never flips
	// routing state. A manual "refresh credits" (forceQuota) must complete
	// before returning so the console row carries the fresh number.
	quotaSupported := providers.QuotaSupported(adapter.Prober)
	if forceQuota && quotaSupported {
		quotaCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if qerr := m.fetchProviderQuotaErr(quotaCtx, account.ID, adapter.Prober); qerr != nil {
			return qerr
		}
	} else if !forceQuota && quotaSupported {
		m.goBackground(func() {
			quotaCtx, cancel := context.WithTimeout(m.runCtx, 5*time.Second)
			defer cancel()
			m.fetchProviderQuota(quotaCtx, account.ID, adapter.Prober)
		})
	}
	return nil
}

// AccountView returns the same projection the accounts list builds, for one
func (m *Manager) RefreshAll(ctx context.Context, forceQuota bool) error {
	if m == nil || m.pool == nil {
		return nil
	}
	// ForEach under the pool lock; ByID clones outside so we never nest locks
	// and dead accounts skip the catalog-sized clone entirely.
	ids := make([]string, 0, m.pool.Counts().Items)
	m.pool.ForEach(func(item Item) bool {
		if item.RuntimeState == "dead" {
			return true
		}
		ids = append(ids, item.ID)
		return true
	})
	var joined error
	for _, id := range ids {
		item, ok := m.pool.ByID(id)
		if !ok {
			continue
		}
		if err := m.refreshOne(ctx, item, forceQuota); err != nil {
			var quotaErr *QuotaRefreshError
			if errors.As(err, &quotaErr) {
				// Background maintenance must remain best-effort. The manual
				// single-account endpoint still returns this typed error so the
				// console can show that quota refresh did not complete.
				continue
			}
			joined = errors.Join(joined, err)
		}
	}
	return joined
}

func (m *Manager) refreshOne(ctx context.Context, item Item, forceQuota bool) error {
	if item.RuntimeState == "dead" {
		return nil
	}
	if item.Runtime == string(providers.RuntimeInProcess) || strings.TrimSpace(item.URL) == "" {
		return m.refreshInProcess(ctx, item, forceQuota)
	}
	// Legacy Qoder child-process workers (and any future Prober-backed child
	// runtime): Probe/Quota go through the Adapter. Qoder's Prober falls back
	// to WorkerClient via locate, so refresh no longer needs a direct
	// WorkerClient health/quota hop here.
	if adapter, ok := m.providers.Get(item.Provider); ok && adapter.Prober != nil {
		return m.refreshInProcess(ctx, item, forceQuota)
	}
	healthVersion := m.nextAccountObservation(item.ID, AccountEventHealth)
	worker := m.workerRuntimeFor(item.Provider)
	if worker == nil {
		err := fmt.Errorf("health account %s: no child-process worker runtime registered", item.ID)
		m.applyHealthObservation(ctx, item.ID, healthVersion, AccountHealthObservation{
			Restarts: item.Restarts, LastError: err.Error(), Status: "error", Kind: KindUnavailable,
		})
		_ = m.store.Observe(ctx, item.ID, "", "error", err.Error(), KindUnavailable)
		return err
	}
	health, statusCode, err := worker.WorkerHealth(ctx, item.URL, m.ProxyAPIKey())
	if err != nil {
		if statusCode == 0 {
			m.applyHealthObservation(ctx, item.ID, healthVersion, AccountHealthObservation{
				Restarts: item.Restarts, LastError: err.Error(), Status: "error", Kind: KindUnavailable,
			})
			_ = m.store.Observe(ctx, item.ID, "", "error", err.Error(), KindUnavailable)
			return fmt.Errorf("health account %s: %w", item.ID, err)
		}
		return fmt.Errorf("decode account %s health: %w", item.ID, err)
	}
	ready := statusCode < 300 && health.OK && health.Ready
	status := "login_required"
	if ready || health.Hot {
		status = "ready"
	} else if health.LastError != "" {
		status = "error"
	}
	m.applyHealthObservation(ctx, item.ID, healthVersion, AccountHealthObservation{
		Ready: ready, Hot: health.Hot, InFlight: health.InFlight, Restarts: item.Restarts,
		LastError: health.LastError, Status: status, UID: health.UID,
	})
	if ready || health.Hot {
		m.resetRestartBackoff(item.ID)
	}
	if err := m.store.Observe(ctx, item.ID, health.UID, status, health.LastError, ""); err != nil {
		return err
	}
	// Fetch quota after the health/observe path so a quota endpoint outage
	// never changes readiness. A successful exhausted snapshot may still
	// keep the account out of request routing.
	if health.Hot || ready {
		// Quota and model discovery are independent upstream operations. Run
		// them concurrently so a quota outage cannot prevent catalog refresh.
		quotaDone := make(chan error, 1)
		go func() { quotaDone <- m.fetchQuota(ctx, item.ID, item.URL, forceQuota) }()
		// Catalog failures are recorded on the account; only quota is propagated.
		_ = m.refreshAccountModels(ctx, item)
		quotaErr := <-quotaDone
		if quotaErr != nil {
			return quotaErr
		}
	}
	return nil
}

func (m *Manager) refreshInProcess(ctx context.Context, item Item, forceQuota bool) error {
	return m.refreshInProcessGated(ctx, item, forceQuota, false)
}

// refreshInProcessAutomatic is the bounded recovery-sweep entry point. It uses
// the same per-account gate as manual refresh, then re-reads both the live pool
// and persisted auth state. If a queued manual refresh already restored the
// account, the stale automatic attempt is skipped before any upstream Probe.
func (m *Manager) refreshInProcessAutomatic(ctx context.Context, item Item) error {
	return m.refreshInProcessGated(ctx, item, false, true)
}

func (m *Manager) refreshInProcessGated(ctx context.Context, item Item, forceQuota, automatic bool) error {
	lease, ok := m.acquireInProcessProbe(ctx, item.ID)
	if !ok {
		if err := ctx.Err(); err != nil {
			return err
		}
		return errInProcessProbeObsolete
	}
	defer lease.release()

	current, err := m.currentInProcessProbeItem(ctx, lease, automatic)
	if err != nil {
		return err
	}
	if automatic && inProcessItemRoutable(current) {
		m.clearInProcessRecovery(item.ID)
		return nil
	}
	if automatic {
		account, err := m.store.Get(ctx, item.ID)
		if err != nil {
			return err
		}
		if !account.Enabled || account.Status == "login_required" || account.LastErrorKind == KindAuth {
			m.clearInProcessRecovery(item.ID)
			return nil
		}
		// The store read can race another lifecycle mutation. Re-read the live
		// pool while the gate still blocks every Probe for this account.
		current, err = m.currentInProcessProbeItem(ctx, lease, true)
		if err != nil {
			return err
		}
		if inProcessItemRoutable(current) {
			m.clearInProcessRecovery(item.ID)
			return nil
		}
	}
	return m.refreshInProcessLocked(ctx, current, forceQuota, lease, automatic)
}

func inProcessItemRoutable(item Item) bool {
	return item.Ready == nil || *item.Ready || (item.Hot != nil && *item.Hot)
}

func (m *Manager) currentInProcessProbeItem(ctx context.Context, lease *inProcessProbeLease, requireRuntime bool) (Item, error) {
	if err := ctx.Err(); err != nil {
		return Item{}, err
	}
	if lease == nil || !lease.isCurrent() {
		return Item{}, errInProcessProbeObsolete
	}
	item, ok := m.pool.ByID(lease.accountID)
	if !ok {
		return Item{}, errInProcessProbeObsolete
	}
	if requireRuntime && item.Runtime != string(providers.RuntimeInProcess) {
		return Item{}, errInProcessProbeObsolete
	}
	return item, nil
}

func (m *Manager) applyInProcessProbeResult(ctx context.Context, lease *inProcessProbeLease, requireRuntime bool, apply func(Item) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return lease.applyIfCurrent(func() error {
		item, ok := m.pool.ByID(lease.accountID)
		if !ok {
			return errInProcessProbeObsolete
		}
		if requireRuntime && item.Runtime != string(providers.RuntimeInProcess) {
			return errInProcessProbeObsolete
		}
		return apply(item)
	})
}

func (m *Manager) refreshInProcessLocked(ctx context.Context, item Item, forceQuota bool, lease *inProcessProbeLease, automatic bool) error {
	adapter, ok := m.providers.Get(item.Provider)
	if !ok || adapter.Prober == nil {
		// No prober registered: leave pool state alone and never hit ""+/health.
		// If the adapter provides a catalog, refresh models so pool routing knows them.
		if ok && adapter.Models != nil {
			_ = m.refreshAccountModels(ctx, item)
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !lease.isCurrent() {
		return errInProcessProbeObsolete
	}
	healthVersion := m.nextAccountObservation(item.ID, AccountEventHealth)
	health, err := adapter.Prober.Probe(ctx, item.ID)
	if errors.Is(err, providers.ErrProbeIncomplete) {
		return nil
	}
	// A canceled caller must not turn its cancellation into an account outage.
	// The probe may return a transport error after the cancel signal wins.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err != nil {
		// A Qoder gateway 401/403 means the PAT is no longer valid, not a
		// transient outage: mark the account login_required so the card shows
		// "re-login" instead of a generic error.
		status, kind := "error", KindUnavailable
		if providers.IsAuthFailure(err) {
			status, kind = "login_required", KindAuth
		}
		applyErr := m.applyInProcessProbeResult(ctx, lease, automatic, func(current Item) error {
			m.applyHealthObservation(ctx, current.ID, healthVersion, AccountHealthObservation{
				Restarts: current.Restarts, LastError: err.Error(), Status: status, Kind: kind,
			})
			return m.store.Observe(ctx, current.ID, "", status, err.Error(), kind)
		})
		if applyErr != nil {
			return applyErr
		}
		return fmt.Errorf("probe account %s: %w", item.ID, err)
	}
	status := "login_required"
	kind := ""
	if health.Ready || health.Hot {
		status = "ready"
	} else if health.LastError != "" {
		status = "error"
		if adapter.Classifier != nil {
			classified := adapter.Classifier.Classify(0, health.LastError)
			if classified.Kind != "" {
				kind = classified.Kind
			}
			if classified.Kind == KindAuth {
				status = "login_required"
			}
		}
	}
	if err := m.applyInProcessProbeResult(ctx, lease, automatic, func(current Item) error {
		m.applyHealthObservation(ctx, current.ID, healthVersion, AccountHealthObservation{
			Ready: health.Ready, Hot: health.Hot, InFlight: health.InFlight, Restarts: current.Restarts,
			LastError: health.LastError, Status: status, Kind: kind, UID: health.UID,
		})
		if health.Ready || health.Hot {
			m.resetRestartBackoff(current.ID)
		}
		return m.store.Observe(ctx, current.ID, health.UID, status, health.LastError, kind)
	}); err != nil {
		return err
	}
	if !health.Ready && !health.Hot {
		return nil
	}
	// Catalog failures are recorded on the account; probe readiness is unchanged.
	_ = m.refreshAccountModels(ctx, item)
	// Quota is fetched after readiness so an upstream quota outage never flips
	// Ready. A manual "refresh credits" (forceQuota) must hit upstream and
	// complete before returning, so the console row it replaces carries the
	// fresh number; the background/manual-list path stays async to keep latency
	// off the list endpoint.
	quotaSupported := providers.QuotaSupported(adapter.Prober)
	if forceQuota && quotaSupported {
		quotaCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if qerr := m.fetchProviderQuotaErr(quotaCtx, item.ID, adapter.Prober); qerr != nil {
			return qerr
		}
	} else if !forceQuota && quotaSupported {
		m.goBackground(func() {
			quotaCtx, cancel := context.WithTimeout(m.runCtx, 5*time.Second)
			defer cancel()
			m.fetchProviderQuota(quotaCtx, item.ID, adapter.Prober)
		})
	}
	return nil
}

func (m *Manager) forceReady(accountID string) bool {
	if m == nil || strings.TrimSpace(accountID) == "" || strings.TrimSpace(m.config.DataDir) == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(m.config.DataDir, "force-ready", accountID))
	return err == nil
}

// probeHealthOnly issues a single GET /health to a worker account with a tight
// 2s deadline. It is the liveness probe used by the maintenance-loop watchdog:
// unlike refreshOne, it does not fetch quota or refresh the model catalog, so a
// 30s-loop call costs one HTTP round-trip, not a quota probe. The pool state
// machine is left to refreshOne and the manual console refresh path; this only
// decides whether the worker process is still alive enough to serve at all.
//
// "Alive" is deliberately loose: a transport error or a non-2xx / non-ok status
// means the process is wedged or gone and worth rebooting, but a 200 with
// ready=false is NOT a failure. A worker that is still starting, rewarming, or
// waiting for login answers /health with ok=true, ready=false — killing it after
// ~90s would loop a healthy-but-warming account. readiness stays refreshOne's
// job; only the daemon being unreachable or unhealthy counts here.
//
// In-process accounts (WorkBuddy / Trae / Devin) have no child-process /health
// endpoint and never need this check — their liveness is the adapter's own
// transport, which the executor already classifies. probeHealthOnly returns
// (true, nil) for them so the watchdog skips them.
func (m *Manager) probeHealthOnly(ctx context.Context, item Item) (bool, error) {
	if item.Runtime == string(providers.RuntimeInProcess) || strings.TrimSpace(item.URL) == "" {
		return true, nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// Prefer Adapter WorkerLiveness so runtime does not hard-code WorkerClient
	// for Qoder (and any future child-process Prober). Fallback keeps the URL
	// ping for registrations that have not implemented the seam yet.
	if adapter, ok := m.providers.Get(item.Provider); ok && adapter.Prober != nil {
		if alive, ok := adapter.Prober.(providers.WorkerLiveness); ok {
			return alive.WorkerAlive(probeCtx, item.ID)
		}
	}
	worker := m.workerRuntimeFor(item.Provider)
	if worker == nil {
		return false, fmt.Errorf("no child-process worker runtime registered for provider %s", item.Provider)
	}
	health, statusCode, err := worker.WorkerHealth(probeCtx, item.URL, m.ProxyAPIKey())
	if err != nil {
		return false, err
	}
	if statusCode >= 300 || !health.OK {
		return false, nil
	}
	return true, nil
}
