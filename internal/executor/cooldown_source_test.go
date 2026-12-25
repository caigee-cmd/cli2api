package executor

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestMarkClassifiedSplitsUpstreamAndGatewayClocks(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a1", Provider: "qoder", Region: "global"})

	p.MarkClassified("a1", Classified{
		Kind: KindQuota, Cooldown: time.Hour, Message: "quota",
		Source: CooldownSourceUpstream,
	})
	item, _ := p.ByID("a1")
	if item.UpstreamDownUntil.IsZero() || !item.GatewayDownUntil.IsZero() {
		t.Fatalf("upstream clock missing or gateway set: up=%v gw=%v", item.UpstreamDownUntil, item.GatewayDownUntil)
	}
	if item.DownUntil.IsZero() {
		t.Fatal("DownUntil must mirror the active upstream clock")
	}

	p.MarkClassified("a1", Classified{
		Kind: KindUnavailable, Cooldown: 30 * time.Second, Message: "idle",
		Source: CooldownSourceGateway, Model: "glm-5.2",
	})
	item, _ = p.ByID("a1")
	if item.ModelGatewayDownUntil["glm-5.2"].IsZero() {
		t.Fatalf("gateway model clock missing: %#v", item.ModelGatewayDownUntil)
	}
	if item.UpstreamDownUntil.IsZero() {
		t.Fatal("account-wide upstream clock must survive a model-scoped gateway cool-down")
	}
	if until, ok := item.ModelDownUntil["glm-5.2"]; !ok || until.IsZero() {
		t.Fatalf("merged model DownUntil missing: %#v", item.ModelDownUntil)
	}
}

func TestClassifyErrorTimeoutsAreGatewaySourced(t *testing.T) {
	classified := ClassifyError(providers.ErrStreamIdle)
	if classified.Source != CooldownSourceGateway {
		t.Fatalf("source = %q, want gateway", classified.Source)
	}
	body := Classify(429, `{"error":{"message":"rate limit"}}`, "", "", "")
	if body.Source != CooldownSourceUpstream {
		t.Fatalf("body source = %q, want upstream", body.Source)
	}
}

func TestClearAccountQuotaCooldownIgnoresGatewayClock(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a1", Provider: "qoder", Region: "global"})
	p.MarkClassified("a1", Classified{
		Kind: KindQuota, Cooldown: time.Hour, Message: "quota exhausted",
		Source: CooldownSourceUpstream,
	})
	p.MarkClassified("a1", Classified{
		Kind: KindNotReady, Cooldown: 30 * time.Second, Message: "worker not ready",
		Source: CooldownSourceGateway,
	})
	item, _ := p.ByID("a1")
	if item.UpstreamKind != KindQuota || item.GatewayKind != KindNotReady {
		t.Fatalf("kinds up=%q gw=%q", item.UpstreamKind, item.GatewayKind)
	}
	p.ClearAccountQuotaCooldown("a1")
	item, _ = p.ByID("a1")
	if !item.UpstreamDownUntil.IsZero() || item.UpstreamKind != "" {
		t.Fatalf("upstream quota clock not cleared: until=%v kind=%q", item.UpstreamDownUntil, item.UpstreamKind)
	}
	if item.GatewayDownUntil.IsZero() || item.GatewayKind != KindNotReady {
		t.Fatalf("gateway clock must survive quota recovery: until=%v kind=%q", item.GatewayDownUntil, item.GatewayKind)
	}
	if !item.DownUntil.Equal(item.GatewayDownUntil) {
		t.Fatalf("merged DownUntil = %v, want gateway clock %v", item.DownUntil, item.GatewayDownUntil)
	}
	if item.LastKind != KindNotReady {
		t.Fatalf("LastKind = %q, want gateway kind %q", item.LastKind, KindNotReady)
	}
}

func TestClearAccountQuotaCooldownRefusesNonQuotaUpstream(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a1", Provider: "qoder", Region: "global"})
	// Auth is account-scoped non-quota; rate_limit without a model must not
	// invent an account clock.
	p.MarkClassified("a1", Classified{
		Kind: KindAuth, Cooldown: time.Hour, Message: "unauthorized",
		Source: CooldownSourceUpstream,
	})
	p.ClearAccountQuotaCooldown("a1")
	item, _ := p.ByID("a1")
	if item.UpstreamDownUntil.IsZero() || item.UpstreamKind != KindAuth {
		t.Fatalf("auth clock must survive quota recovery: %+v", item)
	}
}

func TestClearAccountAuthCooldownPreservesQuotaAndModelClocks(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a1", Provider: "qoder", Region: "global"})
	p.MarkClassified("a1", Classified{
		Kind: KindAuth, Cooldown: time.Hour, Message: "unauthorized",
		Source: CooldownSourceUpstream,
	})
	p.MarkClassified("a1", Classified{
		Kind: KindRateLimit, Model: "glm-5", Cooldown: time.Hour, Message: "rate limited",
		Source: CooldownSourceUpstream,
	})
	p.ClearAccountAuthCooldown("a1")
	item, _ := p.ByID("a1")
	if !item.UpstreamDownUntil.IsZero() || item.UpstreamKind != "" {
		t.Fatalf("auth clock not cleared: %+v", item)
	}
	if until, ok := item.ModelDownUntil["glm-5"]; !ok || until.IsZero() {
		t.Fatalf("model cooldown must survive auth recovery: %+v", item.ModelDownUntil)
	}
}

func TestClearAccountAuthCooldownRefusesQuota(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a1", Provider: "qoder", Region: "global"})
	p.MarkClassified("a1", Classified{
		Kind: KindQuota, Cooldown: time.Hour, Message: "quota",
		Source: CooldownSourceUpstream,
	})
	p.ClearAccountAuthCooldown("a1")
	item, _ := p.ByID("a1")
	if item.UpstreamDownUntil.IsZero() || item.UpstreamKind != KindQuota {
		t.Fatalf("quota clock must survive auth recovery: %+v", item)
	}
}

func TestMarkOKClearsSplitKindsAndUpsertCarriesClocks(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a1", Provider: "qoder", Region: "global"})
	p.MarkClassified("a1", Classified{
		Kind: KindQuota, Cooldown: time.Hour, Message: "quota",
		Source: CooldownSourceUpstream,
	})
	p.MarkClassified("a1", Classified{
		Kind: KindNotReady, Cooldown: 20 * time.Second, Message: "idle",
		Source: CooldownSourceGateway,
	})
	// A runtime re-register builds a bare Item; the split clocks must survive.
	p.Upsert(Item{ID: "a1", Provider: "qoder", Region: "global", ModelsRestricted: true})
	item, _ := p.ByID("a1")
	if item.UpstreamDownUntil.IsZero() || item.GatewayDownUntil.IsZero() {
		t.Fatalf("Upsert dropped split clocks: up=%v gw=%v", item.UpstreamDownUntil, item.GatewayDownUntil)
	}
	if item.UpstreamKind != KindQuota || item.GatewayKind != KindNotReady {
		t.Fatalf("Upsert dropped source kinds: up=%q gw=%q", item.UpstreamKind, item.GatewayKind)
	}
	if item.DownUntil.Before(item.UpstreamDownUntil) {
		t.Fatalf("merged DownUntil %v is earlier than upstream clock %v", item.DownUntil, item.UpstreamDownUntil)
	}
	p.MarkOK("a1", "")
	item, _ = p.ByID("a1")
	if !item.DownUntil.IsZero() || !item.UpstreamDownUntil.IsZero() || !item.GatewayDownUntil.IsZero() ||
		item.UpstreamKind != "" || item.GatewayKind != "" {
		t.Fatalf("MarkOK left cooldown state behind: %+v", item)
	}
}

func TestAccountUpstreamQuotaCoolingLegacyItem(t *testing.T) {
	now := time.Now()
	if !(Item{DownUntil: now.Add(time.Hour), LastKind: KindQuota}).AccountUpstreamQuotaCooling(now) {
		t.Fatal("legacy single-clock quota cooldown must be recognized")
	}
	if (Item{DownUntil: now.Add(time.Hour), LastKind: KindRateLimit}).AccountUpstreamQuotaCooling(now) {
		t.Fatal("legacy rate-limit cooldown is not a quota cooldown")
	}
	if (Item{GatewayDownUntil: now.Add(time.Hour), UpstreamDownUntil: time.Time{}, LastKind: KindQuota}).AccountUpstreamQuotaCooling(now) {
		t.Fatal("gateway-only clock must not be reported as upstream quota cooling")
	}
}
