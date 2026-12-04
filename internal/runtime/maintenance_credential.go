package runtime

import (
	"context"
	"errors"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/events"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Background maintenance cadence. Every value here is a scheduling knob, not
// a product contract: the per-account backoff decides whether a given sweep
// actually calls upstream.
const (
	// maintenanceSweepInterval is how often the loop re-reads accounts and
	// decides what is due. It is intentionally much shorter than any per-account
	// interval so a credential that expires in ten minutes is renewed on the
	// first sweep after it enters the lead window.
	maintenanceSweepInterval = 5 * time.Minute
	// credentialRefreshLead renews a credential before it expires instead of
	// after the next request fails. Ten minutes matches CLIProxyAPI's
	// auto-refresh loop and covers one sweep plus a slow token endpoint.
	credentialRefreshLead = 10 * time.Minute
	credentialCallTimeout = 30 * time.Second
	livenessCallTimeout   = 20 * time.Second
	// maintenanceAccountsPerTick caps upstream calls per sweep so a large
	// fleet does not burst the provider's token or quota endpoint.
	maintenanceAccountsPerTick = 4
	// probeFailureThreshold is how many consecutive liveness failures turn a
	// transient outage into a visible account error. One 502 from a shared edge
	// must not paint every card red.
	probeFailureThreshold = 3
	// dailyCredentialRefresh is the WorkBuddy floor: even without an access
	// expiry, one real refresh per day keeps the refresh-token chain alive.
	dailyCredentialRefresh = 24 * time.Hour
	// defaultQuotaRefreshMinutes is the periodic credit refresh default. Zero
	// on the account, then the provider policy, then this value decides.
	defaultQuotaRefreshMinutes = 30
)

// credentialRefreshBackoff is the wait after consecutive failed renewals.
// Index is the failure count (1-based); out-of-range clamps to the last entry.
var credentialRefreshBackoff = []time.Duration{
	time.Minute,      // 1st failure: likely a flaky edge
	5 * time.Minute,  // 2nd
	30 * time.Minute, // 3rd
	2 * time.Hour,    // 4th and beyond
}

func credentialBackoff(failures int) time.Duration {
	if failures <= 1 {
		return credentialRefreshBackoff[0]
	}
	if failures > len(credentialRefreshBackoff) {
		return credentialRefreshBackoff[len(credentialRefreshBackoff)-1]
	}
	return credentialRefreshBackoff[failures-1]
}

// MaintenanceProbeMinutes is the global liveness period in hours. The value
// comes from the system settings secret so the console can change it without a
// restart; zero disables the unified probe entirely.
func (m *Manager) MaintenanceProbeHours(ctx context.Context) time.Duration {
	raw, ok, err := m.store.GetSecret(ctx, accounts.MaintenanceProbeHoursSecret)
	if err != nil || !ok {
		return accounts.DefaultMaintenanceProbeHours * time.Hour
	}
	hours, parseErr := strconv.Atoi(strings.TrimSpace(raw))
	if parseErr != nil || hours < 0 {
		return accounts.DefaultMaintenanceProbeHours * time.Hour
	}
	return time.Duration(hours) * time.Hour
}

// MaintenanceCredentialRefreshEnabled reports whether the background renewal
// task may run. Default on: it only acts when a credential actually nears
// expiry.
func (m *Manager) MaintenanceCredentialRefreshEnabled(ctx context.Context) bool {
	raw, ok, err := m.store.GetSecret(ctx, accounts.MaintenanceCredentialRefreshSecret)
	if err != nil || !ok {
		return true
	}
	enabled, parseErr := strconv.ParseBool(strings.TrimSpace(raw))
	if parseErr != nil {
		return true
	}
	return enabled
}

// MaintenanceQuotaMinutes returns the periodic credit refresh interval for one
// account: account override, then provider policy, then the global default.
// Zero means the sweep must not touch this account.
func (m *Manager) MaintenanceQuotaMinutes(ctx context.Context, account Account, state accounts.MaintenanceState) int {
	return m.quotaMinutesFor(ctx, account, state, nil)
}

// quotaMinutesFor resolves the same precedence with an optional per-sweep
// cache. The policy read is keyed by provider+region and repeats for every
// account of that family, so one sweep shares the answer.
func (m *Manager) quotaMinutesFor(ctx context.Context, account Account, state accounts.MaintenanceState, cache map[string]int) int {
	if state.QuotaRefreshMins > 0 {
		return state.QuotaRefreshMins
	}
	key := account.Provider + "|" + account.ProviderRegion
	if cache != nil {
		if minutes, ok := cache[key]; ok {
			return minutes
		}
	}
	minutes := defaultQuotaRefreshMinutes
	if policy, ok, err := m.store.GetProviderPolicy(ctx, account.Provider, account.ProviderRegion); err == nil && ok && policy.QuotaRefreshMinutes != nil {
		minutes = *policy.QuotaRefreshMinutes
	} else if raw, ok, err := m.store.GetSecret(ctx, accounts.MaintenanceQuotaMinutesSecret); err == nil && ok {
		if parsed, parseErr := strconv.Atoi(strings.TrimSpace(raw)); parseErr == nil && parsed >= 0 {
			minutes = parsed
		}
	}
	if cache != nil {
		cache[key] = minutes
	}
	return minutes
}

// maintenanceStateMap loads every maintenance row in one query. Each sweep
// needs the state of every account; a per-account GetMaintenance would turn one
// sweep into N queries (and the accounts list into N+1).
func (m *Manager) maintenanceStateMap(ctx context.Context) map[string]accounts.MaintenanceState {
	states, err := m.store.ListMaintenance(ctx)
	if err != nil {
		log.Printf("maintenance state list: %v", err)
		return nil
	}
	out := make(map[string]accounts.MaintenanceState, len(states))
	for _, state := range states {
		out[state.AccountID] = state
	}
	return out
}

// refreshDueCredentials renews credentials that are at or past their lead
// window. It never spawns a full CLI: the provider's Refresher talks to the
// token endpoint directly and persists the rotated credential before returning.
func (m *Manager) refreshDueCredentials(ctx context.Context) {
	if m == nil || m.providers == nil || !m.MaintenanceCredentialRefreshEnabled(ctx) {
		return
	}
	items, err := m.store.List(ctx)
	if err != nil {
		log.Printf("maintenance credential list: %v", err)
		return
	}
	states := m.maintenanceStateMap(ctx)
	now := time.Now()
	var due []Account
	for _, account := range items {
		if ctx.Err() != nil {
			return
		}
		if !account.Enabled {
			continue
		}
		adapter, ok := m.providers.Get(account.Provider)
		if !ok || adapter.Refresher == nil {
			continue
		}
		state := states[account.ID]
		if !m.refreshDue(now, account) {
			continue
		}
		expiry, refreshable, expErr := adapter.Refresher.CredentialExpiry(ctx, account.ID)
		if expErr != nil {
			log.Printf("maintenance expiry account=%s: %v", account.ID, expErr)
			continue
		}
		if !refreshable {
			continue
		}
		expiryDriven := !expiry.IsZero() && !now.Add(credentialRefreshLead).Before(expiry)
		dailyDriven := account.Provider == "workbuddy" && m.dailyRefreshDue(now, state)
		if !expiryDriven && !dailyDriven {
			continue
		}
		due = append(due, account)
	}
	if len(due) > maintenanceAccountsPerTick {
		due = due[:maintenanceAccountsPerTick]
	}
	for i, account := range due {
		if ctx.Err() != nil {
			return
		}
		if i > 0 && !sleepMaintenanceGap(ctx, account.ID, maintenanceAccountGap) {
			return
		}
		m.renewOneCredential(ctx, account)
	}
}

// refreshDue honors the per-account retry deadline so a persistently failing
// renewal backs off instead of hammering the provider every sweep.
func (m *Manager) refreshDue(now time.Time, account Account) bool {
	m.maintMu.Lock()
	defer m.maintMu.Unlock()
	if next, ok := m.refreshNextAt[account.ID]; ok && now.Before(next) {
		return false
	}
	return true
}

func (m *Manager) dailyRefreshDue(now time.Time, state accounts.MaintenanceState) bool {
	if state.LastRefreshAt == "" {
		return true
	}
	parsed, err := time.Parse(time.RFC3339, state.LastRefreshAt)
	if err != nil {
		return true
	}
	return now.Sub(parsed) >= dailyCredentialRefresh
}

// renewOneCredential performs one bounded renewal and records the outcome.
func (m *Manager) renewOneCredential(ctx context.Context, account Account) {
	adapter, ok := m.providers.Get(account.Provider)
	if !ok || adapter.Refresher == nil {
		return
	}
	renewCtx, cancel := context.WithTimeout(ctx, credentialCallTimeout)
	defer cancel()
	err := adapter.Refresher.RefreshCredential(renewCtx, account.ID)
	if err == nil {
		m.maintMu.Lock()
		delete(m.refreshFailures, account.ID)
		delete(m.refreshNextAt, account.ID)
		m.maintMu.Unlock()
		if saveErr := m.store.SaveMaintenanceRefresh(ctx, account.ID, time.Now().UTC(), 0); saveErr != nil {
			log.Printf("maintenance refresh save account=%s: %v", account.ID, saveErr)
		}
		m.events.Publish(events.TypeRefresh, account.ID, "", nil)
		// A renewal is the cheapest moment to refresh credits: the account has
		// just talked to the provider.
		if item, ok := m.pool.ByID(account.ID); ok {
			quotaCtx, quotaCancel := context.WithTimeout(ctx, 10*time.Second)
			m.refreshQuotaOnly(quotaCtx, item)
			quotaCancel()
		}
		return
	}
	m.maintMu.Lock()
	m.refreshFailures[account.ID]++
	failures := m.refreshFailures[account.ID]
	m.refreshNextAt[account.ID] = time.Now().Add(credentialBackoff(failures))
	m.maintMu.Unlock()
	if saveErr := m.store.SaveMaintenanceRefresh(ctx, account.ID, time.Now().UTC(), failures); saveErr != nil {
		log.Printf("maintenance refresh save account=%s: %v", account.ID, saveErr)
	}
	log.Printf("maintenance refresh account=%s failures=%d: %v", account.ID, failures, err)
	// A definitive refusal is terminal: the refresh token itself is dead, so
	// retrying cannot succeed and the operator must re-login. Transient
	// failures (network, 5xx) only back off.
	if errors.Is(err, providers.ErrCredentialRejected) && failures >= probeFailureThreshold {
		// The typed error keeps the original text so the card explains why.
		_ = m.store.Observe(ctx, account.ID, "", "login_required", err.Error(), KindAuth)
	}
}

// probeDueAccounts runs the unified liveness task. It prefers a provider
// Keepaliver (a real usage/catalog read) and falls back to the local Prober.
// Only a credential refusal changes visible state, and only after the failure
// threshold; a shared network outage must not flag every account.
func (m *Manager) probeDueAccounts(ctx context.Context) {
	if m == nil || m.providers == nil {
		return
	}
	interval := m.MaintenanceProbeHours(ctx)
	if interval <= 0 {
		return
	}
	accountsList, err := m.store.List(ctx)
	if err != nil {
		log.Printf("maintenance probe list: %v", err)
		return
	}
	now := time.Now()
	states := m.maintenanceStateMap(ctx)
	type candidate struct {
		account Account
		adapter providers.Adapter
	}
	var due []candidate
	for _, account := range accountsList {
		if ctx.Err() != nil {
			return
		}
		if !account.Enabled {
			continue
		}
		adapter, ok := m.providers.Get(account.Provider)
		if !ok || (adapter.Keepaliver == nil && adapter.Prober == nil) {
			continue
		}
		state := states[account.ID]
		if state.LastProbeAt != "" {
			if parsed, parseErr := time.Parse(time.RFC3339, state.LastProbeAt); parseErr == nil && now.Sub(parsed) < interval {
				continue
			}
		}
		due = append(due, candidate{account: account, adapter: adapter})
	}
	if len(due) > maintenanceAccountsPerTick {
		due = due[:maintenanceAccountsPerTick]
	}
	for i, candidate := range due {
		if ctx.Err() != nil {
			return
		}
		if i > 0 && !sleepMaintenanceGap(ctx, candidate.account.ID, maintenanceAccountGap) {
			return
		}
		m.probeOneAccount(ctx, candidate.account, candidate.adapter)
	}
}

func (m *Manager) probeOneAccount(ctx context.Context, account Account, adapter providers.Adapter) {
	probeCtx, cancel := context.WithTimeout(ctx, livenessCallTimeout)
	defer cancel()
	var err error
	var health providers.AccountHealth
	if adapter.Keepaliver != nil {
		health, err = adapter.Keepaliver.Keepalive(probeCtx, account.ID)
	} else if adapter.Prober != nil {
		health, err = adapter.Prober.Probe(probeCtx, account.ID)
		if errors.Is(err, providers.ErrProbeIncomplete) {
			return
		}
	}
	now := time.Now().UTC()
	if err == nil {
		m.maintMu.Lock()
		delete(m.probeFailures, account.ID)
		m.maintMu.Unlock()
		if saveErr := m.store.SaveMaintenanceProbe(ctx, account.ID, now, 0); saveErr != nil {
			log.Printf("maintenance probe save account=%s: %v", account.ID, saveErr)
		}
		return
	}
	m.maintMu.Lock()
	m.probeFailures[account.ID]++
	failures := m.probeFailures[account.ID]
	m.maintMu.Unlock()
	if saveErr := m.store.SaveMaintenanceProbe(ctx, account.ID, now, failures); saveErr != nil {
		log.Printf("maintenance probe save account=%s: %v", account.ID, saveErr)
	}
	log.Printf("maintenance probe account=%s failures=%d: %v", account.ID, failures, err)
	if failures < probeFailureThreshold {
		return
	}
	status, kind := "error", KindUnavailable
	if errors.Is(err, providers.ErrCredentialRejected) || (health.LastError != "" && adapter.Classifier != nil && adapter.Classifier.Classify(0, health.LastError).Kind == KindAuth) {
		status, kind = "login_required", KindAuth
	}
	_ = m.store.Observe(ctx, account.ID, "", status, err.Error(), kind)
}

// refreshQuotaByPolicy periodically re-reads credits for healthy accounts so
// the dashboard number (and the routing floor that consumes it) does not go
// stale. Exhausted accounts are excluded: the stale-quota ladder in
// refreshStaleQuota owns them and a second fetch would fight its backoff.
func (m *Manager) refreshQuotaByPolicy(ctx context.Context) {
	if m == nil || m.pool == nil {
		return
	}
	accountsList, err := m.store.List(ctx)
	if err != nil {
		log.Printf("maintenance quota list: %v", err)
		return
	}
	accountByID := make(map[string]Account, len(accountsList))
	for _, account := range accountsList {
		accountByID[account.ID] = account
	}
	states := m.maintenanceStateMap(ctx)
	policyCache := map[string]int{}
	now := time.Now()
	count := 0
	for _, item := range m.pool.Items() {
		if ctx.Err() != nil {
			return
		}
		if count >= maintenanceAccountsPerTick {
			return
		}
		if item.RuntimeState == "dead" {
			continue
		}
		if item.Quota != nil && item.Quota.Exceeded {
			continue
		}
		account, ok := accountByID[item.ID]
		if !ok || !account.Enabled {
			continue
		}
		minutes := m.quotaMinutesFor(ctx, account, states[account.ID], policyCache)
		if minutes <= 0 {
			continue
		}
		if item.Quota != nil && item.Quota.FetchedAt != "" {
			if parsed, parseErr := time.Parse(time.RFC3339, item.Quota.FetchedAt); parseErr == nil {
				if now.Sub(parsed) < time.Duration(minutes)*time.Minute {
					continue
				}
			}
		}
		quotaCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		m.refreshQuotaOnly(quotaCtx, item)
		cancel()
		count++
	}
}
