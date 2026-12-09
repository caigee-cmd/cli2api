package executor

import (
	"testing"
	"time"
)

func TestNoCooldownSkipsTransientKinds(t *testing.T) {
	for _, kind := range []string{KindRateLimit, KindUnavailable, KindNotReady, KindQuota} {
		t.Run(kind, func(t *testing.T) {
			p := NewPool([]string{"http://a:3020"}, []string{"a"})
			p.SetNoCooldown("a", true)
			for i := 0; i < 3; i++ {
				p.MarkClassified("a", Classified{Kind: kind, Cooldown: time.Hour, Message: "boom", Failover: true})
			}
			item, _ := p.ByID("a")
			if !item.DownUntil.IsZero() || item.BackoffLevel != 0 {
				t.Fatalf("pool-mode account must not cool: %+v", item)
			}
			if item.LastError != "boom" || item.LastKind != kind {
				t.Fatalf("failure must still be recorded: %+v", item)
			}
			if got, ok := p.Pick("", nil); !ok || got.ID != "a" {
				t.Fatalf("account must stay routable, got %+v ok=%v", got, ok)
			}
		})
	}
}

func TestNoCooldownSkipsModelScopedRateLimit(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.SetNoCooldown("a", true)
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "glm-5", Cooldown: time.Hour, Message: "capacity", Failover: true})
	item, _ := p.ByID("a")
	if len(item.ModelDownUntil) != 0 || len(item.ModelBackoff) != 0 {
		t.Fatalf("model cooldown must not be written: %+v", item)
	}
}

func TestNoCooldownStillCoolsAuthFailures(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.SetNoCooldown("a", true)
	p.MarkClassified("a", Classified{Kind: KindAuth, Cooldown: time.Hour, Message: "401", Failover: true})
	item, _ := p.ByID("a")
	if item.DownUntil.IsZero() {
		t.Fatalf("auth failure must still cool a pool-mode account: %+v", item)
	}
}

func TestSetNoCooldownClearsExistingCooldown(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Message: "429", Failover: true})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "glm-5", Cooldown: time.Hour, Message: "capacity", Failover: true})
	p.SetNoCooldown("a", true)
	item, _ := p.ByID("a")
	if !item.NoCooldown || !item.DownUntil.IsZero() || len(item.ModelDownUntil) != 0 {
		t.Fatalf("enabling pool mode must drop existing cooldowns: %+v", item)
	}
}

func TestNoCooldownOffKeepsNormalCooldown(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.SetNoCooldown("a", true)
	p.SetNoCooldown("a", false)
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Message: "429", Failover: true})
	if item, _ := p.ByID("a"); item.DownUntil.IsZero() {
		t.Fatalf("cooldown must apply once pool mode is off: %+v", item)
	}
}

func TestUpsertCarriesNoCooldown(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.Upsert(Item{ID: "a", URL: "http://a:3020", NoCooldown: true})
	if item, _ := p.ByID("a"); !item.NoCooldown {
		t.Fatalf("Upsert must apply NoCooldown: %+v", item)
	}
}
