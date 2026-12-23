package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

type blockedPositiveQuotaProber struct {
	started chan struct{}
	release chan struct{}
}

func (p *blockedPositiveQuotaProber) Probe(context.Context, string) (providers.AccountHealth, error) {
	return providers.AccountHealth{Ready: true}, nil
}

func (p *blockedPositiveQuotaProber) Quota(ctx context.Context, _ string) (*providers.QuotaInfo, error) {
	close(p.started)
	select {
	case <-p.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return positiveQuotaInfo(), nil
}

type positiveQuotaProber struct{}

func (positiveQuotaProber) Probe(context.Context, string) (providers.AccountHealth, error) {
	return providers.AccountHealth{Ready: true}, nil
}

func (positiveQuotaProber) Quota(context.Context, string) (*providers.QuotaInfo, error) {
	return positiveQuotaInfo(), nil
}

func positiveQuotaInfo() *providers.QuotaInfo {
	return &providers.QuotaInfo{
		ProviderID: "workbuddy", Total: 100, Remaining: 100, Used: 0,
		FetchedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Packages: []providers.QuotaPackage{{
			Size: 100, Remain: 100, Unit: "credits", Scope: "account-fefo", EndsAt: time.Now().Add(time.Hour).Unix(),
		}},
	}
}

func TestPositiveQuotaProbeCannotClearNewerQuotaCooldown(t *testing.T) {
	manager, accountID, _ := newFEFORefreshFixture(t)
	prober := &blockedPositiveQuotaProber{started: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		manager.fetchProviderQuota(context.Background(), accountID, prober)
		close(done)
	}()
	select {
	case <-prober.started:
	case <-time.After(time.Second):
		t.Fatal("quota probe did not start")
	}

	manager.pool.MarkClassified(accountID, executor.Classified{
		Kind: executor.KindQuota, Source: executor.CooldownSourceUpstream,
		Cooldown: time.Hour, Message: "quota exhausted",
	})
	close(prober.release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("quota probe did not finish")
	}
	item, _ := manager.pool.ByID(accountID)
	if !item.AccountUpstreamQuotaCooling(time.Now()) {
		t.Fatal("a probe started before the quota failure cleared its newer cooldown")
	}

	manager.fetchProviderQuota(context.Background(), accountID, positiveQuotaProber{})
	item, _ = manager.pool.ByID(accountID)
	if item.AccountUpstreamQuotaCooling(time.Now()) {
		t.Fatal("a later positive quota probe did not clear the existing cooldown")
	}
}
