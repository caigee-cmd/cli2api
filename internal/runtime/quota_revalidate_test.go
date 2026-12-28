package runtime

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// Any provider that parks a whole account on a quota classification needs its
// snapshot refreshed, not just Devin: otherwise the card keeps a stale snapshot
// for the entire cool-down window (up to 24h) and nothing re-probes.
func TestQuotaNeedsRevalidationCoversAccountQuotaCooldown(t *testing.T) {
	now := time.Now()
	cooling := Item{ID: "d1", Provider: "devin", LastKind: accounts.KindQuota, DownUntil: now.Add(48 * time.Hour)}
	if !quotaNeedsRevalidation(cooling, now) {
		t.Fatal("devin account cooled for quota must be revalidated even with a healthy snapshot")
	}
	expired := cooling
	expired.DownUntil = now.Add(-time.Minute)
	if quotaNeedsRevalidation(expired, now) {
		t.Fatal("expired cooldown needs no revalidation")
	}
	rate := cooling
	rate.LastKind = accounts.KindRateLimit
	if quotaNeedsRevalidation(rate, now) {
		t.Fatal("non-quota cooldowns are untouched")
	}
	other := cooling
	other.Provider = "workbuddy"
	if !quotaNeedsRevalidation(other, now) {
		t.Fatal("a non-devin account-wide quota cooldown is revalidated too")
	}
	otherModelScoped := other
	otherModelScoped.UpstreamKind = accounts.KindRateLimit
	if quotaNeedsRevalidation(otherModelScoped, now) {
		t.Fatal("the upstream clock kind wins when it is set")
	}
	exceeded := Item{ID: "x", Provider: "workbuddy", Quota: &QuotaSnapshot{Exceeded: true}}
	if !quotaNeedsRevalidation(exceeded, now) {
		t.Fatal("exceeded snapshots are still revalidated")
	}
}
