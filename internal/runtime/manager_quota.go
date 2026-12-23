package runtime

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/events"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// QuotaRefreshError reports an upstream quota refresh failure without
// implying that the account itself is unhealthy or unavailable.
type QuotaRefreshError struct{ Err error }

func (e *QuotaRefreshError) Error() string { return e.Err.Error() }
func (e *QuotaRefreshError) Unwrap() error { return e.Err }

// Quota snapshots: pool MergeQuota then Store.SaveQuota. Worker JSON is Qoder-only;
// in-process providers use AccountProber.Quota.

func (m *Manager) fetchProviderQuota(ctx context.Context, accountID string, prober providers.AccountProber) {
	if prober == nil {
		return
	}
	release, ok := m.acquireQuotaFetch(ctx, accountID)
	if !ok {
		return
	}
	defer release()
	cooldownGeneration := m.pool.AccountQuotaCooldownGeneration(accountID)
	info, err := prober.Quota(ctx, accountID)
	if err != nil || info == nil || !quotaInfoHasWindows(info) {
		// An empty snapshot is "not fetched yet", not a zero balance. Saving it
		// makes the account card render 0/0 and hides a later real reading.
		return
	}
	quota := quotaSnapshotFromInfo(info)
	if info.ProviderID == "kiro" {
		m.preserveStoredOverage(ctx, accountID, quota)
	}
	m.persistQuota(ctx, accountID, quota)
	m.clearRecoveredQuotaCooldown(accountID, info, cooldownGeneration)
}

// fetchProviderQuotaErr is fetchProviderQuota but surfaces a genuine
// quota-probe failure so a manual "refresh credits" can report that the number
// could not be refreshed. An empty/unknown snapshot is a clean no-op because
// some providers have no quota endpoint at all. A quota outage still never
// flips readiness in persistQuota.
func (m *Manager) fetchProviderQuotaErr(ctx context.Context, accountID string, prober providers.AccountProber) error {
	_, err := m.fetchProviderQuotaSnapshot(ctx, accountID, prober, true)
	return err
}

// fetchProviderQuotaSnapshot probes credits. publish stores that snapshot
// and, for Kiro, keeps a confirmed switch the payload omitted. SyncOverage
// passes publish false: it already holds the switch it just read and writes
// the quota once, so this probe cannot flash the previous status.
func (m *Manager) fetchProviderQuotaSnapshot(ctx context.Context, accountID string, prober providers.AccountProber, publish bool) (*QuotaSnapshot, error) {
	if prober == nil {
		return nil, nil
	}
	release, ok := m.acquireQuotaFetch(ctx, accountID)
	if !ok {
		return nil, &QuotaRefreshError{Err: ctx.Err()}
	}
	defer release()
	cooldownGeneration := m.pool.AccountQuotaCooldownGeneration(accountID)
	info, err := prober.Quota(ctx, accountID)
	if err != nil {
		return nil, &QuotaRefreshError{Err: fmt.Errorf("fetch quota account=%s: %w", accountID, err)}
	}
	if info == nil || !quotaInfoHasWindows(info) {
		// Several providers deliberately have no quota endpoint, while others
		// return an unknown shape for a region without a usage route. That is
		// "nothing to display", not an account failure or a fake zero balance.
		return nil, nil
	}
	quota := quotaSnapshotFromInfo(info)
	if publish && info.ProviderID == "kiro" {
		m.preserveStoredOverage(ctx, accountID, quota)
	}
	if publish {
		m.persistQuota(ctx, accountID, quota)
		m.clearRecoveredQuotaCooldown(accountID, info, cooldownGeneration)
	}
	return quota, nil
}

// preserveStoredOverage keeps a confirmed Kiro switch on a credit refresh
// that did not report one. A billed amount already on that refresh stays.
func (m *Manager) preserveStoredOverage(ctx context.Context, accountID string, quota *QuotaSnapshot) {
	if m == nil {
		return
	}
	keepStoredOverage(m.quotaFor(ctx, accountID), quota)
}

// quotaSnapshotFromInfo maps a provider QuotaInfo onto the persisted snapshot,
// keeping provider-specific fields (WorkBuddy expiry/packages, Codex plan) from
// leaking onto other providers.
func quotaSnapshotFromInfo(info *providers.QuotaInfo) *QuotaSnapshot {
	unit := info.Unit
	if unit == "" {
		unit = "credits"
	}
	quota := &QuotaSnapshot{
		Used:       info.Used,
		Total:      info.Total,
		Remaining:  info.Remaining,
		Percentage: info.Percentage,
		Unit:       unit,
		Exceeded:   info.Exceeded,
		FetchedAt:  info.FetchedAt,
		Windows:    quotaWindowsFromInfo(info.Windows),
	}
	if info.ProviderID == "codearts" {
		quota.PeriodEndDate = info.PeriodEndDate
		quota.ExpiringSoonCredits = info.ExpiringSoonCredits
	}
	// Qoder reports a plan/add-on/organization-package breakdown that the
	// browser/worker path persists; carry it through so a token account's card
	// shows the same detail lines instead of collapsing to a single headline.
	if info.ProviderID == "qoder" {
		quota.HasAddOn = info.HasAddOn
		quota.AddOnUsed = info.AddOnUsed
		quota.AddOnTotal = info.AddOnTotal
		quota.AddOnRemaining = info.AddOnRemaining
		quota.AddOnUnit = info.AddOnUnit
		quota.AddOnAvailable = info.AddOnAvailable
		quota.HasResourcePackage = info.HasResourcePackage
		quota.ResourcePackageUsed = info.ResourcePackageUsed
		quota.ResourcePackageTotal = info.ResourcePackageTotal
		quota.ResourcePackageRemaining = info.ResourcePackageRemaining
		quota.ResourcePackageUnit = info.ResourcePackageUnit
		quota.ResourcePackageAvailable = info.ResourcePackageAvailable
	}
	// Package-expiry detail comes from WorkBuddy packs, MiniMax Code credit
	// detail, and QwenWork active wallets. Keep other providers from leaking a
	// stale or fabricated expiry into the snapshot.
	if info.ProviderID == "workbuddy" || info.ProviderID == "minimaxcode" || info.ProviderID == "qwenwork" {
		quota.ExpiresAt = info.ExpiresAt
		quota.ExpiringRemain = info.ExpiringRemain
		quota.Packages = quotaPackagesFromInfo(info.Packages)
	}
	// Codex, Kiro and MiniMax Code report a subscription tier the account card
	// shows.
	if info.ProviderID == "codex" || info.ProviderID == "kiro" || info.ProviderID == "minimaxcode" {
		quota.Plan = strings.TrimSpace(info.Plan)
	}
	if info.ProviderID == "kiro" && info.Overage != nil {
		quota.OverageStatus = info.Overage.Status
		quota.OverageCapability = info.Overage.Capability
		quota.OverageCap = info.Overage.Cap
		quota.OverageRate = info.Overage.Rate
		quota.OverageCurrent = info.Overage.Current
	}
	return quota
}

// clearRecoveredQuotaCooldown drops an account-wide quota cooldown once a fresh
// quota snapshot proves the account can serve again.
//
// It used to run for Devin only. Every provider parks the whole account on a
// quota classification, so every provider needed the same release path;
// otherwise the account stayed parked for the full cool-down window (up to 24h)
// even after the provider reported capacity. The release is evidence-based: it
// needs an explicit capacity number from the provider, so a provider that does
// not report quota can never clear a cooldown by staying silent.
func (m *Manager) clearRecoveredQuotaCooldown(accountID string, info *providers.QuotaInfo, generation uint64) {
	if m == nil || info == nil || info.Exceeded {
		return
	}
	if !quotaInfoShowsCapacity(info) {
		return
	}
	if m.pool.ClearAccountQuotaCooldownIfGeneration(accountID, generation) {
		m.Flush()
	}
}

// quotaInfoShowsCapacity reports whether the snapshot is positive evidence that
// the account has capacity right now.
//
// Windows are the provider's authoritative aggregate bucket view when present.
// Some adapters also attach per-package expiry details, while others can fetch
// those details only on a best-effort endpoint, so package metadata must not
// veto a positive aggregate window. Packages are the fallback evidence when a
// provider has no windows. A provider that reports only numbers must report
// remaining capacity because percentage direction is not part of the contract.
func quotaInfoShowsCapacity(info *providers.QuotaInfo) bool {
	if info == nil || info.Exceeded {
		return false
	}
	if len(info.Windows) > 0 {
		return quotaWindowsHaveRemaining(info.Windows)
	}
	if len(info.Packages) > 0 {
		return quotaPackagesHaveCapacity(info.Packages, time.Now())
	}
	if info.Remaining > 0 {
		return true
	}
	if info.AddOnAvailable != nil && *info.AddOnAvailable && info.AddOnRemaining > 0 {
		return true
	}
	if info.ResourcePackageAvailable != nil && *info.ResourcePackageAvailable && info.ResourcePackageRemaining > 0 {
		return true
	}
	return false
}

func quotaPackagesHaveCapacity(packages []providers.QuotaPackage, now time.Time) bool {
	if len(packages) == 0 {
		return false
	}
	live := false
	for _, pkg := range packages {
		if pkg.Scope != accounts.QuotaPackageScopeAccountFEFO || (pkg.Unit != "" && pkg.Unit != "credits") {
			return false
		}
		if pkg.Remain > 0 && (pkg.EndsAt <= 0 || pkg.EndsAt > now.Unix()) {
			live = true
		}
	}
	return live
}

func quotaWindowsHaveRemaining(windows []providers.QuotaWindow) bool {
	if len(windows) == 0 {
		return false
	}
	for _, window := range windows {
		if window.Exceeded || window.Remaining <= 0 {
			return false
		}
	}
	return true
}

func quotaPackagesFromInfo(packages []providers.QuotaPackage) []accounts.QuotaPackage {
	if len(packages) == 0 {
		return nil
	}
	out := make([]accounts.QuotaPackage, 0, len(packages))
	for _, pkg := range packages {
		unit := pkg.Unit
		if unit == "" {
			unit = "credits"
		}
		out = append(out, accounts.QuotaPackage{
			Remain:  pkg.Remain,
			Used:    pkg.Used,
			Size:    pkg.Size,
			Unit:    unit,
			Scope:   pkg.Scope,
			EndsAt:  pkg.EndsAt,
			EndTime: pkg.EndTime,
		})
	}
	return out
}

func quotaInfoHasWindows(info *providers.QuotaInfo) bool {
	if info == nil {
		return false
	}
	// HasAddOn and HasResourcePackage are presence bits. Their numeric
	// fields can be explicit zero facts and must still be persisted.
	if len(info.Windows) > 0 || len(info.Packages) > 0 || info.HasAddOn || info.HasResourcePackage {
		return true
	}
	return info.Total > 0 || info.Used > 0 || info.Remaining > 0 || info.Percentage > 0 || info.Exceeded
}

func quotaWindowsFromInfo(windows []providers.QuotaWindow) []accounts.QuotaWindow {
	if len(windows) == 0 {
		return nil
	}
	out := make([]accounts.QuotaWindow, 0, len(windows))
	for _, window := range windows {
		unit := window.Unit
		if unit == "" {
			unit = "credits"
		}
		out = append(out, accounts.QuotaWindow{
			ID:         window.ID,
			Label:      window.Label,
			Used:       window.Used,
			Total:      window.Total,
			Remaining:  window.Remaining,
			Percentage: window.Percentage,
			Unit:       unit,
			ResetAt:    window.ResetAt,
			Exceeded:   window.Exceeded,
		})
	}
	return out
}

func (m *Manager) persistQuota(ctx context.Context, accountID string, quota *QuotaSnapshot) {
	if quota == nil {
		return
	}
	forcedRoute := m.forceReady(accountID)
	if forcedRoute {
		// Keep the local force-ready route override without fabricating quota
		// facts. A nil routing image fails open, while account views fall back to
		// the canonical snapshot persisted below.
		m.pool.MergeQuota(accountID, nil)
	} else {
		m.pool.MergeQuota(accountID, quota)
	}
	if err := m.store.SaveQuota(ctx, accountID, quota); err != nil {
		log.Printf("persist quota account=%s: %v", accountID, err)
		return
	}
	if m.events != nil {
		m.events.Publish(events.TypeQuota, accountID, "", events.QuotaState{AccountID: accountID, Quota: quota})
	}
}

func (m *Manager) fetchQuota(ctx context.Context, accountID, workerURL string, force bool) error {
	if strings.TrimSpace(workerURL) == "" {
		return fmt.Errorf("quota worker URL is empty")
	}
	worker := m.workerRuntimeFor("")
	if item, ok := m.pool.ByID(accountID); ok {
		worker = m.workerRuntimeFor(item.Provider)
	}
	if worker == nil {
		return &QuotaRefreshError{Err: fmt.Errorf("fetch quota account=%s: no child-process worker runtime registered", accountID)}
	}
	quota, err := worker.WorkerQuota(ctx, workerURL, m.ProxyAPIKey(), force)
	if err != nil || quota == nil {
		if err != nil {
			return &QuotaRefreshError{Err: fmt.Errorf("fetch quota account=%s: %w", accountID, err)}
		}
		return &QuotaRefreshError{Err: fmt.Errorf("fetch quota account=%s: empty response", accountID)}
	}
	m.persistQuota(ctx, accountID, workerQuotaSnapshot(quota))
	return nil
}
