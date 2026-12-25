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
	// Every source (prober, legacy worker, forced snapshot) runs through the
	// same QuotaFetcher pipeline: gate -> generation -> fetch -> validity ->
	// state machine -> pool -> store -> cooldown recovery.
	_, _ = m.fetchQuotaSample(ctx, accountID, proberQuotaFetcher{prober: prober}, true)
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
	// Several providers deliberately have no quota endpoint, while others
	// return an unknown shape for a region without a usage route. That is
	// "nothing to display", not an account failure or a fake zero balance:
	// the fetcher returns an empty result and fetchQuotaSample returns nil.
	return m.fetchQuotaSample(ctx, accountID, proberQuotaFetcher{prober: prober}, publish)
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
	remainingKnown := quotaRemainingEvidenceFromInfo(info)
	quota.HasRemaining = remainingKnown
	quota.Confidence = string(providers.QuotaConfidenceUnknown)
	if quotaInfoHasWindows(info) {
		quota.Confidence = string(providers.QuotaConfidenceConfirmed)
	} else if info.Unit != "" {
		quota.Confidence = string(providers.QuotaConfidenceUnknown)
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
	release := m.suppressPoolRequestOutcomes(accountID)
	defer release()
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
	if quotaWindowsHaveNumericEvidence(info.Windows) || len(info.Packages) > 0 || info.HasAddOn || info.HasResourcePackage {
		return true
	}
	return info.RemainingReported || info.Total > 0 || info.Used > 0 || info.Remaining > 0 || info.Percentage > 0 || info.Exceeded
}

func quotaWindowsHaveNumericEvidence(windows []providers.QuotaWindow) bool {
	for _, window := range windows {
		if window.Exceeded || window.Total > 0 || window.Remaining > 0 || window.Used > 0 || window.Percentage > 0 {
			return true
		}
	}
	return false
}

func quotaRemainingEvidenceFromInfo(info *providers.QuotaInfo) bool {
	if info == nil {
		return false
	}
	if info.RemainingReported || info.Remaining != 0 || info.Total > 0 || info.Used > 0 || info.Percentage > 0 || info.Exceeded {
		return true
	}
	for _, window := range info.Windows {
		if window.Remaining > 0 || window.Total > 0 {
			return true
		}
	}
	return false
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
	m.persistQuotaEvent(ctx, accountID, quota, quotaEventOptions{})
}

type quotaEventOptions struct {
	version            uint64
	source             string
	info               *providers.QuotaInfo
	cooldownGeneration uint64
}

// persistQuotaEvent applies a published quota snapshot through the account
// state machine (which projects the immutable snapshot into the pool), then
// persists the canonical image and publishes the console event. A stale
// versioned sample is dropped before any pool or store write.
func (m *Manager) persistQuotaEvent(ctx context.Context, accountID string, quota *QuotaSnapshot, opts quotaEventOptions) bool {
	if quota == nil {
		return false
	}
	if m.accountState == nil {
		m.applyQuotaProjectionDirect(accountID, quota)
	} else {
		source := strings.TrimSpace(opts.source)
		if source == "" {
			if opts.info != nil {
				source = AccountEventSourceProber
			} else {
				source = AccountEventSourceQuota
			}
		}
		snapshot, accepted := m.accountState.Apply(ctx, AccountEvent{
			AccountID: accountID,
			Kind:      AccountEventQuota,
			Version:   opts.version,
			Epoch:     m.currentStartEpoch(accountID),
			Source:    source,
			Quota: &AccountQuotaObservation{
				Snapshot:           cloneQuotaSnapshot(quota),
				Info:               cloneProviderQuotaInfo(opts.info),
				Published:          true,
				CooldownGeneration: opts.cooldownGeneration,
			},
		})
		if !accepted {
			return false
		}
		m.persistQuotaFact(ctx, accountID, snapshot, source)
	}
	if m.store != nil {
		if err := m.store.SaveQuota(ctx, accountID, quota); err != nil {
			log.Printf("persist quota account=%s: %v", accountID, err)
			return true
		}
	}
	if m.events != nil {
		m.events.Publish(events.TypeQuota, accountID, "", events.QuotaState{AccountID: accountID, Quota: quota})
	}
	return true
}

// persistQuotaFact writes the provider-neutral quota fact alongside the
// canonical quota JSON when the backing store supports durable facts. The
// snapshot's fact carries the confidence derived from upstream evidence; an
// unknown observation keeps nil Remaining/Total so it never becomes zero.
func (m *Manager) persistQuotaFact(ctx context.Context, accountID string, snapshot AccountSnapshot, source string) {
	if m == nil || m.store == nil || snapshot.Quota == nil || snapshot.Quota.Fact == nil {
		return
	}
	factStore, ok := m.store.(quotaFactStore)
	if !ok {
		return
	}
	fact := snapshot.Quota.Fact.Clone()
	if fact.Confidence.Effective() == "" {
		fact.Confidence = providers.QuotaConfidenceUnknown
	}
	if err := fact.Validate(); err != nil {
		log.Printf("quota fact invalid account=%s: %v", accountID, err)
		return
	}
	if fact.Source == "" {
		fact.Source = source
	}
	observedAt := snapshot.ObservedAt
	if observedAt.IsZero() {
		observedAt = time.Now().UTC()
	}
	if _, err := factStore.SaveQuotaFact(ctx, accountID, snapshot.StateVersion, observedAt, fact); err != nil {
		log.Printf("persist quota fact account=%s version=%d: %v", accountID, snapshot.StateVersion, err)
	}
}

// quotaSample is the one canonical shape every quota path publishes. Keeping
// the raw QuotaInfo alongside the persisted snapshot lets recovery decide from
// upstream facts instead of trying to infer them from merged/overage images.
type quotaSample struct {
	info     *providers.QuotaInfo
	snapshot *QuotaSnapshot
	// recovery is a local projection for forced/worker samples that have no
	// raw QuotaInfo. Explicit facts (Exceeded, positive balance, presence bits)
	// only; it must never turn an unknown all-zero payload into "recovered".
	recovery *providers.QuotaInfo
	// version is the state-machine observation version captured before the
	// fetch; a stale sample is dropped instead of overwriting newer state.
	version uint64
	// source labels where the sample came from (prober|worker|forced).
	source string
}

// validQuotaSample applies the shared "did upstream actually say anything"
// rule. A zero-only payload without a presence bit is unknown, not a real
// zero balance; persisting it hides the next real reading and can trip the
// credit floor.
func validQuotaSample(sample quotaSample) bool {
	if sample.snapshot == nil {
		return false
	}
	if sample.info != nil {
		return quotaInfoHasWindows(sample.info)
	}
	snap := sample.snapshot
	return snap.Exceeded || snap.HasAddOn || snap.HasResourcePackage ||
		snap.Total > 0 || snap.Used > 0 || snap.Remaining > 0 || snap.Percentage > 0 ||
		len(snap.Windows) > 0 || len(snap.Packages) > 0
}

// publishQuotaSample is the fixed order every quota source must use:
// gate -> generation capture -> fetch -> validity -> persist -> cooldown
// recovery. publish=false is the read-only probe path used by overage sync:
// it returns the sample without writing or clearing a cooldown.
func (m *Manager) publishQuotaSample(ctx context.Context, accountID string, sample quotaSample, publish bool, cooldownGeneration uint64) *QuotaSnapshot {
	if !validQuotaSample(sample) {
		return nil
	}
	quota := sample.snapshot
	if sample.info != nil && sample.info.ProviderID == "kiro" {
		m.preserveStoredOverage(ctx, accountID, quota)
	}
	// A confirmed persisted fact must never be overwritten by an estimated or
	// unknown sample from a weaker source. This is the monotonic confidence
	// rule for late/legacy quota observations: only a confirmed fact can
	// replace an existing confirmed fact; estimated/unknown may fill an
	// unknown slot but cannot erase confirmed capacity evidence.
	if sample.source == AccountEventSourceWorker || sample.source == AccountEventSourceForced {
		if previous, ok := m.AccountSnapshot(accountID); ok && previous.Quota != nil && previous.Quota.Fact != nil &&
			previous.Quota.Fact.Confidence == providers.QuotaConfidenceConfirmed {
			return nil
		}
	}
	if publish {
		if !m.persistQuotaEvent(ctx, accountID, quota, quotaEventOptions{
			version:            sample.version,
			source:             sample.source,
			info:               sample.info,
			cooldownGeneration: cooldownGeneration,
		}) {
			// The state machine fenced this observation as stale; do not let
			// it clear a newer cooldown.
			return nil
		}
		recovery := sample.info
		if recovery == nil {
			recovery = sample.recovery
		}
		m.clearRecoveredQuotaCooldown(accountID, recovery, cooldownGeneration)
	}
	return quota
}

// fetchQuota is the legacy child-process worker quota path. It shares the
// unified QuotaFetcher pipeline with the in-process prober: same per-account
// gate, generation capture, validity rule, state-machine event, persistence
// and cooldown recovery.
func (m *Manager) fetchQuota(ctx context.Context, accountID, workerURL string, force bool) error {
	if strings.TrimSpace(workerURL) == "" {
		return fmt.Errorf("quota worker URL is empty")
	}
	worker := m.workerRuntimeFor("")
	if item, ok := m.pool.ByID(accountID); ok {
		worker = m.workerRuntimeFor(item.Provider)
	}
	fetcher := workerQuotaFetcher{
		worker:      worker,
		workerURL:   workerURL,
		proxyAPIKey: m.ProxyAPIKey(),
		force:       force,
	}
	_, err := m.fetchQuotaSample(ctx, accountID, fetcher, true)
	return err
}
