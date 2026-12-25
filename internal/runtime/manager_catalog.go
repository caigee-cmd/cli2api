package runtime

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// CatalogHealthRecorder records per-provider L0 refresh outcomes. control.CatalogHealth
// satisfies it without runtime importing control.
type CatalogHealthRecorder interface {
	Attempt(provider string)
	Success(provider string, models int, clientVersion string)
	Failure(provider string, err error)
}

const (
	CatalogRefreshTypeEmptyResult = "empty_result"
	CatalogRefreshCodeEmptyModels = "EMPTY_MODELS"
)

// CatalogRefreshError reports a successfully decoded catalog response that
// contains no model usable for routing.
type CatalogRefreshError struct {
	Type string
	Code string
	Err  error
}

func (e *CatalogRefreshError) Error() string {
	if e == nil {
		return "catalog refresh failed"
	}
	detail := ""
	if e.Err != nil {
		detail = ": " + e.Err.Error()
	}
	return fmt.Sprintf("catalog refresh failed type=%s code=%s%s", strings.TrimSpace(e.Type), strings.TrimSpace(e.Code), detail)
}

func (e *CatalogRefreshError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Per-account catalog snapshots on Pool items. Qoder uses worker /admin/models
// or the in-process bridge; other providers use adapter.Models(). Display
// catalogs project from these L0 snapshots — there is no second network fetch.

const modelCatalogTTL = 5 * time.Minute

// catalogFailureBackoff and catalogFailureLogInterval keep a persistently
// failing catalog refresh (e.g. custom GROUP_CLOSED while the group is outside
// its open hours) from being retried on every request or spamming the log.
// The log interval is deliberately longer than the first retry window: health
// state remains live, but an unchanged provider outage is reported only once
// per hour rather than once per probe.
// Manual/forced refreshes bypass the backoff; the last error stays visible in
// CatalogHealth and the account row.
const (
	catalogFailureBackoff     = modelCatalogTTL
	catalogFailureLogInterval = time.Hour
	// A refresh that keeps failing is retried less and less often. A broken
	// credential (an expired refresh token, for example) otherwise costs one
	// upstream call and one log line every five minutes for as long as the
	// account stays in the pool, and the operator cannot tell a permanent auth
	// failure from a transient outage. A successful refresh resets the ladder.
	catalogFailureSecondBackoff = 15 * time.Minute
	catalogFailureMaxBackoff    = time.Hour
	catalogFailureEscalateLevel = 3
)

type catalogLogState struct {
	signature string
	loggedAt  time.Time
}

type catalogAttempt struct {
	done chan struct{}
	err  error
}

// errCatalogRefreshBackoff lets the control-plane L0 scheduler put a missing
// account back on its short retry gate without treating the skipped probe as a
// new upstream failure.
var errCatalogRefreshBackoff = errors.New("catalog refresh is in backoff")

func (m *Manager) catalogNow() time.Time {
	if m != nil && m.catalogClock != nil {
		return m.catalogClock()
	}
	return time.Now()
}

func (m *Manager) catalogRefreshBlocked(id string) bool {
	if m == nil || id == "" {
		return false
	}
	now := m.catalogNow()
	m.catalogMu.Lock()
	defer m.catalogMu.Unlock()
	until, ok := m.catalogRetryAt[id]
	return ok && now.Before(until)
}

// refreshAccountModels is the automatic entry point. It coalesces concurrent
// work and honors the account's failure backoff before probing upstream.
func (m *Manager) refreshAccountModels(ctx context.Context, item Item) error {
	return m.refreshAccountModelsForced(ctx, item, false)
}

// refreshAccountModelsForced coalesces concurrent catalog requests for one
// account onto a single upstream call. Forced refreshes are reserved for
// operator/versionfeed actions; automatic refresh paths must not bypass a
// recorded failure backoff. Waiters receive the leader's result and remain
// bounded by their own context.
func (m *Manager) refreshAccountModelsForced(ctx context.Context, item Item, force bool) (err error) {
	if m == nil || m.pool == nil || item.ID == "" {
		return nil
	}
	if !force && m.catalogRefreshBlocked(item.ID) {
		return errCatalogRefreshBackoff
	}
	m.catalogMu.Lock()
	if m.catalogInflight == nil {
		m.catalogInflight = map[string]*catalogAttempt{}
	}
	if existing := m.catalogInflight[item.ID]; existing != nil {
		m.catalogMu.Unlock()
		select {
		case <-existing.done:
			return existing.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	attempt := &catalogAttempt{done: make(chan struct{})}
	m.catalogInflight[item.ID] = attempt
	m.catalogMu.Unlock()

	defer func() {
		m.catalogMu.Lock()
		attempt.err = err
		delete(m.catalogInflight, item.ID)
		close(attempt.done)
		m.catalogMu.Unlock()
	}()
	catalogVersion := m.nextAccountObservation(item.ID, AccountEventCatalog)
	return m.fetchAccountModels(ctx, item, catalogVersion)
}

// noteCatalogFailure records a failed refresh and returns the backoff it just
// applied plus the consecutive failure count, so the caller can announce a
// permanent-looking failure once without logging under the lock.
func (m *Manager) noteCatalogFailure(id string) (time.Duration, int) {
	if m == nil || id == "" {
		return catalogFailureBackoff, 0
	}
	now := m.catalogNow()
	m.catalogMu.Lock()
	if m.catalogRetryAt == nil {
		m.catalogRetryAt = map[string]time.Time{}
	}
	if m.catalogFailures == nil {
		m.catalogFailures = map[string]int{}
	}
	m.catalogFailures[id]++
	level := m.catalogFailures[id]
	backoff := catalogFailureBackoff
	switch {
	case level >= catalogFailureEscalateLevel:
		backoff = catalogFailureMaxBackoff
	case level == 2:
		backoff = catalogFailureSecondBackoff
	}
	m.catalogRetryAt[id] = now.Add(backoff)
	m.catalogMu.Unlock()
	return backoff, level
}

func (m *Manager) noteCatalogSuccess(id string) {
	if m == nil || id == "" {
		return
	}
	m.catalogMu.Lock()
	delete(m.catalogRetryAt, id)
	delete(m.catalogLogs, id)
	delete(m.catalogFailures, id)
	m.catalogMu.Unlock()
}

// resetCatalogFailureLevel restarts the escalation ladder without touching the
// retry deadline, so a forced attempt cannot make the automatic refresh cadence
// jump to the top of the ladder.
func (m *Manager) resetCatalogFailureLevel(id string) {
	if m == nil || id == "" {
		return
	}
	m.catalogMu.Lock()
	delete(m.catalogFailures, id)
	m.catalogMu.Unlock()
}

// forgetCatalogState drops the per-account catalog bookkeeping so a removed
// account leaves nothing behind in the retry, log or failure maps.
func (m *Manager) forgetCatalogState(id string) {
	if m == nil || id == "" {
		return
	}
	m.catalogMu.Lock()
	delete(m.catalogRetryAt, id)
	delete(m.catalogLogs, id)
	delete(m.catalogFailures, id)
	m.catalogMu.Unlock()
}

// logCatalogFailure prints a catalog failure unless the same account already
// emitted the identical message within catalogFailureLogInterval.
// catalogRefreshLogPrefix distinguishes an expected provider availability
// window from a real catalog failure. GROUP_CLOSED is an upstream state (the
// account's group is outside its open hours), not a decode/configuration bug;
// keeping it in the "deferred" bucket prevents a healthy failover from looking
// like a gateway failure in the operator log.
func catalogRefreshLogPrefix(err error) string {
	var providerErr *providers.Error
	if errors.As(err, &providerErr) && providerErr != nil {
		code := strings.ToUpper(strings.TrimSpace(providerErr.Code))
		message := strings.ToLower(providerErr.Message)
		if code == "GROUP_CLOSED" || strings.Contains(message, "group closed") || strings.Contains(message, "分组未到开启时间") {
			return "catalog refresh deferred"
		}
	}
	return "catalog refresh failed"
}

func (m *Manager) logCatalogFailure(item Item, message string) {
	if m == nil {
		log.Print(message)
		return
	}
	now := m.catalogNow()
	m.catalogMu.Lock()
	if m.catalogLogs == nil {
		m.catalogLogs = map[string]catalogLogState{}
	}
	entry := m.catalogLogs[item.ID]
	if entry.signature == message && !entry.loggedAt.IsZero() && now.Sub(entry.loggedAt) < catalogFailureLogInterval {
		m.catalogMu.Unlock()
		return
	}
	m.catalogLogs[item.ID] = catalogLogState{signature: message, loggedAt: now}
	m.catalogMu.Unlock()
	log.Print(message)
}

// EnsureModelCatalogs refreshes per-account catalogs that are missing, older
// than the TTL, or stamped with a client version that lags versionfeed.
// Failures leave the previous snapshot in place and never flip readiness or
// cooldown.
func (m *Manager) EnsureModelCatalogs(ctx context.Context, force bool) {
	if m == nil || m.pool == nil {
		return
	}
	now := m.catalogNow()
	var stale []Item
	// Scan under the pool lock; retain only the identity fields fetchAccountModels
	// needs so fresh Catalog/Models/cooldown maps are never cloned here.
	m.pool.ForEach(func(item Item) bool {
		if !force && item.Models != nil && !item.ModelsAt.IsZero() && now.Sub(item.ModelsAt) < modelCatalogTTL &&
			!catalogIdentityStale(item.CatalogVersionChannel, item.CatalogClientVersion) {
			return true
		}
		stale = append(stale, catalogRefreshTarget(item))
		return true
	})
	if !force && len(stale) > 0 {
		filtered := stale[:0]
		for _, item := range stale {
			if !m.catalogRefreshBlocked(item.ID) {
				filtered = append(filtered, item)
			}
		}
		stale = filtered
	}
	if len(stale) == 0 {
		return
	}
	if force {
		// A forced refresh (versionfeed promotion or an operator action) restarts
		// the escalation ladder for the accounts it covers, so a single forced
		// attempt cannot push the automatic cadence out by an hour.
		for _, item := range stale {
			m.resetCatalogFailureLevel(item.ID)
		}
	}
	if ctx.Err() != nil {
		return
	}
	// Coalesce the automatic fan-out itself. Per-account refreshes already
	// singleflight upstream calls, but without this gate every request during a
	// slow refresh would still spawn a goroutine that waits on the same leader.
	if !force {
		m.catalogMu.Lock()
		if m.catalogEnsureRunning {
			m.catalogMu.Unlock()
			return
		}
		m.catalogEnsureRunning = true
		m.catalogMu.Unlock()
	}
	// Keep the caller non-blocking (request prepare calls this on the hot path)
	// but run the fan-out under the Manager lifecycle so Close waits for the
	// fetch goroutines before the store closes.
	m.goBackground(func() {
		if !force {
			defer func() {
				m.catalogMu.Lock()
				m.catalogEnsureRunning = false
				m.catalogMu.Unlock()
			}()
		}
		runCtx := m.runCtx
		if runCtx == nil {
			runCtx = ctx
		}
		const maxConcurrent = 4
		sem := make(chan struct{}, maxConcurrent)
		var wg sync.WaitGroup
		for _, item := range stale {
			if runCtx.Err() != nil {
				break
			}
			wg.Add(1)
			go func(it Item) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
					// Catalog failures are recorded on the account by fetchAccountModels.
					if force {
						_ = m.refreshAccountModelsForced(runCtx, it, true)
					} else {
						_ = m.refreshAccountModels(runCtx, it)
					}
				case <-runCtx.Done():
				}
			}(item)
		}
		wg.Wait()
	})
}

// RefreshAccountCatalogs refreshes the named accounts synchronously. It keeps
// the historical explicit/manual behavior and bypasses catalog backoff.
func (m *Manager) RefreshAccountCatalogs(ctx context.Context, accountIDs []string) error {
	return m.RefreshAccountCatalogsForced(ctx, accountIDs, true)
}

// RefreshAccountCatalogsForced refreshes the named accounts synchronously.
// Empty accountIDs means the whole pool. Automatic bulk refreshes must pass
// force=false so an account with a recorded failure backoff is skipped; named
// refreshes keep force=true because the caller is explicitly asking for that
// account. Returns the first account error when specific IDs were requested;
// bulk refresh aggregates into health only.
func (m *Manager) RefreshAccountCatalogsForced(ctx context.Context, accountIDs []string, force bool) error {
	if m == nil || m.pool == nil {
		return nil
	}
	var items []Item
	if len(accountIDs) == 0 {
		items = make([]Item, 0, m.pool.Counts().Items)
		m.pool.ForEach(func(item Item) bool {
			if !force && m.catalogRefreshBlocked(item.ID) {
				return true
			}
			items = append(items, catalogRefreshTarget(item))
			return true
		})
	} else {
		items = make([]Item, 0, len(accountIDs))
		skippedBackoff := false
		for _, id := range accountIDs {
			if !force && m.catalogRefreshBlocked(id) {
				skippedBackoff = true
				continue
			}
			if item, ok := m.pool.ByID(id); ok {
				items = append(items, catalogRefreshTarget(item))
			}
		}
		if len(items) == 0 && !force && skippedBackoff {
			return errCatalogRefreshBackoff
		}
	}
	if len(items) == 0 {
		return nil
	}
	const maxConcurrent = 4
	sem := make(chan struct{}, maxConcurrent)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for _, item := range items {
		select {
		case <-ctx.Done():
			wg.Wait()
			return ctx.Err()
		default:
		}
		wg.Add(1)
		go func(it Item) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
				var err error
				if force {
					err = m.refreshAccountModelsForced(ctx, it, true)
				} else {
					err = m.refreshAccountModels(ctx, it)
				}
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
				}
			case <-ctx.Done():
			}
		}(item)
	}
	wg.Wait()
	if len(accountIDs) > 0 {
		return firstErr
	}
	return nil
}

// ExpireCatalogsForChannels clears ModelsAt for accounts on the given
// versionfeed channels and kicks a background L0 refresh.
func (m *Manager) ExpireCatalogsForChannels(channels ...string) {
	if m == nil || m.pool == nil {
		return
	}
	if n := m.pool.ExpireCatalogs(channels...); n == 0 {
		return
	}
	// EnsureModelCatalogs dispatches its own tracked background task and
	// returns without waiting for the upstream fetches.
	m.EnsureModelCatalogs(m.runCtx, true)
}

func (m *Manager) catalogHealth() CatalogHealthRecorder {
	if m == nil {
		return nil
	}
	return m.catalogHealthRecorder
}

// catalogRefreshTarget keeps the scalars fetchAccountModels reads after the
// pool lock is released. Catalog / Models / cooldown maps stay on the live
// entry and are never retained from a ForEach callback.
func catalogRefreshTarget(item Item) Item {
	return Item{
		ID:       item.ID,
		Provider: item.Provider,
		Region:   item.Region,
		URL:      item.URL,
		Runtime:  item.Runtime,
	}
}

func catalogModelsUsable(models []providers.ModelInfo) bool {
	for _, model := range models {
		public := strings.TrimSpace(model.PublicModel)
		if public == "" {
			public = strings.TrimSpace(model.NativeModel)
		}
		canonical := executor.CanonicalModelID(public)
		if canonical != "" && canonical != "auto" {
			return true
		}
	}
	return false
}

func (m *Manager) applyCatalogModels(ctx context.Context, item Item, models []providers.ModelInfo, clientVersion, versionChannel string, catalogVersion uint64) error {
	if !catalogModelsUsable(models) {
		err := &CatalogRefreshError{
			Type: CatalogRefreshTypeEmptyResult,
			Code: CatalogRefreshCodeEmptyModels,
			Err:  errors.New("provider returned no usable models"),
		}
		m.recordCatalogFailure(item, err)
		m.logCatalogErr(item, err)
		return err
	}
	// The state machine fences out-of-order catalog observations by version
	// and projects the accepted immutable snapshot into the pool.
	accepted := m.applyCatalogObservation(ctx, item.ID, catalogVersion, AccountCatalogObservation{
		Models:         cloneModelInfos(models),
		ClientVersion:  clientVersion,
		VersionChannel: versionChannel,
	}, m.catalogNow())
	if accepted {
		m.recordCatalogSuccess(item, len(models), clientVersion)
	}
	return nil
}

func (m *Manager) fetchAccountModels(ctx context.Context, item Item, catalogVersion uint64) error {
	if m == nil || m.pool == nil || item.ID == "" {
		return nil
	}
	health := m.catalogHealth()
	if health != nil {
		health.Attempt(item.Provider)
	}
	channel, requestedVersion := catalogIdentity(item.Provider, item.Region)
	adapter, registered := m.providers.Get(item.Provider)
	registeredWorker := registered && adapter.Worker != nil
	if !registeredWorker && (item.Runtime == string(providers.RuntimeInProcess) || strings.TrimSpace(item.URL) == "") {
		return m.fetchProviderModels(ctx, item, channel, requestedVersion, catalogVersion)
	}
	if registered && adapter.Models != nil {
		models, err := adapter.Models.Models(ctx, item.ID)
		if err != nil {
			m.recordCatalogFailure(item, err)
			m.logCatalogErr(item, err)
			return err
		}
		// Stamp the identity selected before the upstream call. If versionfeed
		// promotes or the adapter reports a fallback during the request, the
		// result remains visibly stale and a later refresh cannot mistake it for
		// the newly selected version.
		return m.applyCatalogModels(ctx, item, models, requestedVersion, channel, catalogVersion)
	}
	// Fallback for tests / incomplete registries without adapter.Models:
	// talk to the legacy child-process worker /admin/models through the
	// provider worker seam. Production Qoder registers Models on the Adapter
	// and never reaches this hop.
	worker := m.workerRuntimeFor(item.Provider)
	if worker == nil {
		err := fmt.Errorf("provider %s has no model catalog", item.Provider)
		m.recordCatalogFailure(item, err)
		return err
	}
	models, status, rawBody, err := worker.WorkerModels(ctx, item.URL, m.ProxyAPIKey())
	if err != nil || status >= 300 {
		if err == nil {
			err = fmt.Errorf("models status=%d", status)
		}
		m.recordCatalogFailure(item, err)
		m.logCatalogRefresh(item, status, rawBody, err)
		return err
	}
	return m.applyCatalogModels(ctx, item, models, requestedVersion, channel, catalogVersion)
}

func (m *Manager) recordCatalogSuccess(item Item, models int, clientVersion string) {
	m.noteCatalogSuccess(item.ID)
	if health := m.catalogHealth(); health != nil {
		health.Success(item.Provider, models, clientVersion)
	}
}

func (m *Manager) recordCatalogFailure(item Item, err error) {
	if err == nil {
		err = errors.New("catalog refresh failed")
	}
	backoff, level := m.noteCatalogFailure(item.ID)
	if health := m.catalogHealth(); health != nil {
		health.Failure(item.Provider, err)
	}
	if level == catalogFailureEscalateLevel && providers.IsAuthFailure(err) {
		// Escalation is actionable for a broken credential (typically an
		// expired refresh token). A temporary GROUP_CLOSED/transport outage
		// stays visible in CatalogHealth without turning every retry into an
		// operator-facing "keeps failing" alarm.
		log.Printf("catalog refresh keeps failing account=%s provider=%s consecutive=%d next_attempt_in=%s",
			item.ID, item.Provider, level, backoff)
	}
}

func (m *Manager) logCatalogErr(item Item, err error) {
	var resultErr *CatalogRefreshError
	var transport providers.TransportError
	var statusErr providers.HTTPStatusError
	var providerErr *providers.Error
	switch {
	case errors.As(err, &resultErr) && resultErr != nil:
		detail := ""
		if resultErr.Err != nil {
			detail = resultErr.Err.Error()
		}
		m.logCatalogFailure(item, fmt.Sprintf("catalog refresh failed account=%s provider=%s stage=result type=%s code=%s error=%q",
			item.ID, item.Provider, resultErr.Type, resultErr.Code, detail))
	case errors.As(err, &statusErr):
		m.logCatalogFailure(item, fmt.Sprintf(catalogRefreshLogPrefix(err)+" account=%s provider=%s stage=status status=%d body=%q", item.ID, item.Provider, statusErr.Status, providers.RedactUpstreamBody(statusErr.Body, 256)))
	case errors.As(err, &transport):
		m.logCatalogFailure(item, fmt.Sprintf(catalogRefreshLogPrefix(err)+" account=%s provider=%s stage=http: %v", item.ID, item.Provider, err))
	case errors.As(err, &providerErr) && providerErr != nil:
		m.logCatalogFailure(item, fmt.Sprintf(catalogRefreshLogPrefix(err)+" account=%s provider=%s stage=provider status=%d code=%q message=%q", item.ID, item.Provider, providerErr.Status, providerErr.Code, providers.RedactUpstreamBody(providerErr.Message, 256)))
	default:
		m.logCatalogFailure(item, fmt.Sprintf(catalogRefreshLogPrefix(err)+" account=%s provider=%s stage=decode: %v", item.ID, item.Provider, err))
	}
}

func (m *Manager) logCatalogRefresh(item Item, status int, rawBody string, err error) {
	var transport providers.TransportError
	var statusErr providers.HTTPStatusError
	var providerErr *providers.Error
	switch {
	case errors.As(err, &statusErr):
		m.logCatalogFailure(item, fmt.Sprintf(catalogRefreshLogPrefix(err)+" account=%s provider=%s stage=status status=%d body=%q", item.ID, item.Provider, statusErr.Status, providers.RedactUpstreamBody(statusErr.Body, 256)))
	case errors.As(err, &transport):
		m.logCatalogFailure(item, fmt.Sprintf(catalogRefreshLogPrefix(err)+" account=%s provider=%s stage=http: %v", item.ID, item.Provider, err))
	case errors.As(err, &providerErr) && providerErr != nil:
		m.logCatalogFailure(item, fmt.Sprintf(catalogRefreshLogPrefix(err)+" account=%s provider=%s stage=provider status=%d code=%q message=%q", item.ID, item.Provider, providerErr.Status, providerErr.Code, providers.RedactUpstreamBody(providerErr.Message, 256)))
	case err != nil && status == 0:
		m.logCatalogFailure(item, fmt.Sprintf(catalogRefreshLogPrefix(err)+" account=%s provider=%s stage=request: %v", item.ID, item.Provider, err))
	case err != nil:
		m.logCatalogFailure(item, fmt.Sprintf(catalogRefreshLogPrefix(err)+" account=%s provider=%s stage=decode: %v", item.ID, item.Provider, err))
	default:
		snippet := providers.RedactUpstreamBody(rawBody, 256)
		m.logCatalogFailure(item, fmt.Sprintf(catalogRefreshLogPrefix(err)+" account=%s provider=%s stage=status status=%d body=%q", item.ID, item.Provider, status, snippet))
	}
}

func (m *Manager) fetchProviderModels(ctx context.Context, item Item, channel, requestedVersion string, catalogVersion uint64) error {
	if m.providers == nil {
		return fmt.Errorf("providers registry unavailable")
	}
	adapter, ok := m.providers.Get(item.Provider)
	if !ok || adapter.Models == nil {
		return fmt.Errorf("provider %s has no model catalog", item.Provider)
	}
	models, err := adapter.Models.Models(ctx, item.ID)
	if err != nil {
		m.recordCatalogFailure(item, err)
		m.logCatalogErr(item, err)
		return err
	}
	return m.applyCatalogModels(ctx, item, models, requestedVersion, channel, catalogVersion)
}
