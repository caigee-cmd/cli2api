package runtime

import (
	"context"
	"fmt"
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
		snap, err = adapter.Overage.SetOverage(syncCtx, accountID, *enabled)
		if err == nil {
			if *enabled {
				snap.Status = "ENABLED"
			} else {
				snap.Status = "DISABLED"
			}
		}
	}
	if err != nil {
		return accounts.AccountView{}, err
	}

	quota := m.quotaFor(syncCtx, accountID)
	if adapter.Prober != nil {
		if qerr := m.fetchProviderQuotaErr(syncCtx, accountID, adapter.Prober); qerr == nil {
			if fresh := m.quotaFor(syncCtx, accountID); fresh != nil {
				quota = fresh
			}
		}
	}
	if quota == nil {
		quota = &accounts.QuotaSnapshot{Unit: "credits"}
	}
	if quota.FetchedAt == "" {
		quota.FetchedAt = snap.CheckedAt
	}
	applyOverageSnapshot(quota, snap)
	m.persistQuota(syncCtx, accountID, quota)
	return m.AccountView(syncCtx, accountID)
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
	if snap.Status == "ENABLED" && snap.Cap > 0 {
		unit := quota.Unit
		if unit == "" {
			unit = "credits"
		}
		remaining := snap.Cap - snap.Current
		if remaining < 0 {
			remaining = 0
		}
		pct := 0.0
		if snap.Cap > 0 {
			pct = snap.Current / snap.Cap * 100
			if pct > 100 {
				pct = 100
			}
		}
		kept = append(kept, accounts.QuotaWindow{
			ID: "overage", Label: "Overage", Used: snap.Current, Total: snap.Cap,
			Remaining: remaining, Percentage: pct, Unit: unit, Exceeded: remaining <= 0,
		})
		if credits != nil && credits.Exceeded {
			quota.Used = snap.Current
			quota.Total = snap.Cap
			quota.Remaining = remaining
			quota.Percentage = pct
			quota.Exceeded = remaining <= 0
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
