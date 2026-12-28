package executor

import (
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/route"
)

// candidateFromItem projects a Pool Item into a core/route.Candidate snapshot
// with the full readiness evaluation. Production uses candidateFromRoutableItem,
// which stamps the checks pickRouteLocked already performed; this full
// projection is the oracle the core/route parity tests compare against, so it
// lives beside them instead of in the production file.
func candidateFromItem(item Item, q RouteQuery, now time.Time) route.Candidate {
	ready := true
	if item.Ready != nil {
		ready = *item.Ready
	}
	model := effectiveModel(item, q)
	expiry, _ := fefoExpiry(item, model, now)
	remaining, remainingKnown := fefoQuotaRemaining(item)
	return route.Candidate{
		ID:                 item.ID,
		Provider:           item.Provider,
		Region:             item.Region,
		Ready:              ready,
		InFlight:           item.InFlight,
		MaxInFlight:        item.MaxInFlight,
		DownUntilOK:        !itemDown(item, now) && !itemModelDown(item, q, now),
		ScheduleClosed:     !itemScheduleOpen(item, now),
		HasModel:           itemHasModel(item, model),
		Priority:           routeItemWeight(item, q),
		ProviderFamily:     accounts.NormalizeProviderFamily(item.Provider),
		FEFOExpiry:         expiry,
		FEFORemaining:      remaining,
		FEFORemainingKnown: remainingKnown,
		FEFOResetAt:        fefoQuotaResetAt(item, now),
	}
}
