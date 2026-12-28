package runtime

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// SyncOverage reads or sets the upstream overage switch, then stores it on
// the account quota. enabled == nil only reads. A credit refresh runs after
// the switch call so the spendable window matches what AWS just reported.
func (m *Manager) SyncOverage(ctx context.Context, accountID string, enabled *bool) (accounts.AccountView, error) {
	if m == nil || m.store == nil {
		return accounts.AccountView{}, fmt.Errorf("account manager not ready")
	}
	account, err := m.store.Get(ctx, accountID)
	if err != nil {
		return accounts.AccountView{}, err
	}
	if m.providers == nil {
		return accounts.AccountView{}, providers.ErrUnsupported
	}
	adapter, ok := m.providers.Get(account.Provider)
	if !ok || adapter.Overage == nil {
		return accounts.AccountView{}, providers.ErrUnsupported
	}
	syncCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if m.runCtx != nil {
		stop := context.AfterFunc(m.runCtx, cancel)
		defer stop()
	}

	var snap providers.OverageSnapshot
	if enabled == nil {
		snap, err = adapter.Overage.FetchOverage(syncCtx, accountID)
	} else {
		// SetOverage already forces the status to the value it just wrote.
		snap, err = adapter.Overage.SetOverage(syncCtx, accountID, *enabled)
	}
	if err != nil {
		return accounts.AccountView{}, err
	}

	// quotaFor hands back the pool's quota pointer. Copy it before editing.
	// PickRoute reads that same object, and an in-place write races with it.
	quota := cloneQuotaSnapshot(m.quotaFor(syncCtx, accountID))
	if adapter.Prober != nil {
		// Probe without publishing. The publishing refresh would keep the
		// previous switch and emit it before this call stores the status it
		// just read, so the console would flash the old value.
		if fresh, qerr := m.fetchProviderQuotaSnapshot(syncCtx, accountID, adapter.Prober, false); qerr == nil && fresh != nil {
			quota = fresh
		}
	}
	if quota == nil {
		// No unit and no totals. Routing treats that like a nil quota:
		// unknown, and not blocked by the credit floor. A Unit of
		// "credits" with Remaining 0 would trip the floor.
		quota = &accounts.QuotaSnapshot{}
	}
	if quota.FetchedAt == "" {
		quota.FetchedAt = snap.CheckedAt
	}
	applyOverageSnapshot(quota, snap)
	m.persistQuota(syncCtx, accountID, quota)
	return m.AccountView(syncCtx, accountID)
}

// cloneQuotaSnapshot copies the snapshot and its windows. The pool stores
// the original pointer and routing reads it without a write lock around the
// fields, so a caller that edits quota must edit the copy.
func cloneQuotaSnapshot(quota *accounts.QuotaSnapshot) *accounts.QuotaSnapshot {
	if quota == nil {
		return nil
	}
	copied := *quota
	if quota.ExpiringSoonCredits != nil {
		v := *quota.ExpiringSoonCredits
		copied.ExpiringSoonCredits = &v
	}
	if quota.AddOnAvailable != nil {
		v := *quota.AddOnAvailable
		copied.AddOnAvailable = &v
	}
	if quota.ResourcePackageAvailable != nil {
		v := *quota.ResourcePackageAvailable
		copied.ResourcePackageAvailable = &v
	}
	copied.Windows = append([]accounts.QuotaWindow(nil), quota.Windows...)
	copied.Packages = append([]accounts.QuotaPackage(nil), quota.Packages...)
	return &copied
}

func (m *Manager) quotaFor(ctx context.Context, accountID string) *accounts.QuotaSnapshot {
	if m == nil {
		return nil
	}
	if m.pool != nil {
		if item, ok := m.pool.ByID(accountID); ok && item.Quota != nil {
			return item.Quota
		}
	}
	if m.store == nil {
		return nil
	}
	account, err := m.store.Get(ctx, accountID)
	if err != nil {
		return nil
	}
	return account.Quota
}

// applyOverageSnapshot writes the switch onto a quota snapshot and keeps the
// spendable window aligned with it. An enabled allowance with room replaces
// the routing totals only after the plan credits are already exhausted.
func applyOverageSnapshot(quota *accounts.QuotaSnapshot, snap providers.OverageSnapshot) {
	if quota == nil {
		return
	}
	quota.OverageStatus = snap.Status
	quota.OverageCapability = snap.Capability
	quota.OverageCap = snap.Cap
	quota.OverageRate = snap.Rate
	quota.OverageCurrent = snap.Current

	kept := make([]accounts.QuotaWindow, 0, len(quota.Windows)+1)
	var credits *accounts.QuotaWindow
	for _, window := range quota.Windows {
		if window.ID == "overage" {
			continue
		}
		kept = append(kept, window)
		if window.ID == "credits" && credits == nil {
			copy := kept[len(kept)-1]
			credits = &copy
		}
	}
	if used, total, remaining, pct, exceeded, ok := snap.Spendable(); ok {
		unit := quota.Unit
		if unit == "" {
			unit = "credits"
		}
		kept = append(kept, accounts.QuotaWindow{
			ID: "overage", Label: "Overage", Used: used, Total: total,
			Remaining: remaining, Percentage: pct, Unit: unit, Exceeded: exceeded,
		})
		if credits != nil && credits.Exceeded {
			quota.Used = used
			quota.Total = total
			quota.Remaining = remaining
			quota.Percentage = pct
			quota.Exceeded = exceeded
		}
	} else if credits != nil {
		quota.Used = credits.Used
		quota.Total = credits.Total
		quota.Remaining = credits.Remaining
		quota.Percentage = credits.Percentage
		quota.Exceeded = credits.Exceeded
	}
	quota.Windows = kept
}

// overageStatusKnown is true only for a switch AWS actually named.
// UNKNOWN is the local default for a payload that omitted overageConfiguration.
func overageStatusKnown(status string) bool {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "ENABLED", "DISABLED":
		return true
	default:
		return false
	}
}

// keepStoredOverage keeps a confirmed switch when a later credit refresh
// did not name one. Kiro's scheduled quota read uses the CodeWhisperer host.
// The switch itself is owned by the Q host, and a CodeWhisperer payload that
// omits overageConfiguration must not turn a stored ENABLED back into UNKNOWN.
// Only the status and capability come from prev. A breakdown can carry a
// fresh billed amount without the switch; those figures stay on next.
// A refresh with no figures keeps prev's cap, rate, and current.
// prev and next must not be the same pointer: next is the snapshot about to
// be stored, and this edits only next.
func keepStoredOverage(prev, next *accounts.QuotaSnapshot) {
	if next == nil || prev == nil || prev == next || overageStatusKnown(next.OverageStatus) || !overageStatusKnown(prev.OverageStatus) {
		return
	}
	snap := providers.OverageSnapshot{
		Status:     prev.OverageStatus,
		Capability: prev.OverageCapability,
		Cap:        prev.OverageCap,
		Rate:       prev.OverageRate,
		Current:    prev.OverageCurrent,
	}
	if next.OverageCap > 0 || next.OverageCurrent > 0 {
		snap.Cap = next.OverageCap
		snap.Rate = next.OverageRate
		snap.Current = next.OverageCurrent
	}
	applyOverageSnapshot(next, snap)
}
