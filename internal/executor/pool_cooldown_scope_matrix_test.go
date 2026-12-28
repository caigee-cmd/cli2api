package executor

import (
	"testing"
	"time"
)

// Cooldown scope contract, one row per failure kind.
//
// Model-scoped failures (rate limit, 5xx, timeouts, …) must cool only the model
// that failed so the same personal account keeps serving its other models.
// Only auth, quota, and worker readiness may park the whole account. Catalog
// errors (model_not_available) and client errors (invalid_request) write no
// clock at all, and a model-scoped kind without a model name must not invent an
// account-wide park as a fallback.
func TestCooldownScopeMatrix(t *testing.T) {
	accountWide := map[string]bool{
		KindAuth:     true,
		KindQuota:    true,
		KindNotReady: true,
	}
	kinds := []string{
		KindAuth, KindQuota, KindNotReady,
		KindRateLimit, KindUnavailable, KindInvalidRequest, KindModelNotAvailable, KindCanceled,
		"stream_idle_timeout", "first_byte_timeout", "nonstream_timeout",
	}
	for _, kind := range kinds {
		kind := kind
		t.Run(kind+"_with_model", func(t *testing.T) {
			p := NewPool(nil, nil)
			p.Upsert(Item{ID: "a", Provider: "qoder", Models: []string{"glm-5.3", "deepseek-v4-flash"}})
			p.MarkClassified("a", Classified{
				Kind: kind, Model: "glm-5.3", Cooldown: time.Hour, Failover: true, Message: "boom",
			})
			item, _ := p.ByID("a")
			switch {
			case accountWide[kind]:
				if item.DownUntil.IsZero() {
					t.Fatalf("%s must cool the whole account: %+v", kind, item)
				}
				if len(item.ModelDownUntil) != 0 {
					t.Fatalf("%s must not write a model clock: %+v", kind, item.ModelDownUntil)
				}
				if retry := p.RetryAfter(item, "deepseek-v4-flash"); retry <= 0 {
					t.Fatalf("%s must block sibling models, retry=%v", kind, retry)
				}
			case kind == KindModelNotAvailable || kind == KindCanceled || kind == KindInvalidRequest:
				if !item.DownUntil.IsZero() || len(item.ModelDownUntil) != 0 {
					t.Fatalf("%s must write no cooldown clock: %+v", kind, item)
				}
			default:
				if !item.DownUntil.IsZero() {
					t.Fatalf("%s parked the whole account: %+v", kind, item)
				}
				if _, ok := item.ModelDownUntil["glm-5.3"]; !ok {
					t.Fatalf("%s missing model clock: %+v", kind, item.ModelDownUntil)
				}
				if retry := p.RetryAfter(item, "glm-5.3"); retry <= 0 {
					t.Fatalf("%s must cool the failing model, retry=%v", kind, retry)
				}
				if picked, ok := p.PickRoute(RouteQuery{PublicModel: "deepseek-v4-flash"}); !ok || picked.ID != "a" {
					t.Fatalf("%s must leave sibling models routable, got %+v ok=%v", kind, picked, ok)
				}
			}

			// Decide must report the same scope MarkClassified applies.
			wantScope := CoolScopeModel
			switch {
			case accountWide[kind]:
				wantScope = CoolScopeAccount
			case kind == KindModelNotAvailable || kind == KindCanceled || kind == KindInvalidRequest:
				wantScope = CoolScopeNone
			}
			if got := Decide(Classified{Kind: kind, Model: "glm-5.3", Cooldown: time.Hour, Failover: true}, true, 1).Scope; got != wantScope {
				t.Fatalf("%s Decide scope=%q want %q", kind, got, wantScope)
			}
		})
	}
}

// A model-scoped failure that never learned the model must keep the account in
// rotation instead of falling back to an account-wide park.
func TestModelScopedFailureWithoutModelStaysRoutable(t *testing.T) {
	for _, kind := range []string{KindRateLimit, KindUnavailable, "stream_idle_timeout"} {
		kind := kind
		t.Run(kind, func(t *testing.T) {
			p := NewPool(nil, nil)
			p.Upsert(Item{ID: "a", Provider: "qoder", Models: []string{"glm-5.3"}})
			p.MarkClassified("a", Classified{Kind: kind, Cooldown: time.Hour, Failover: true, Message: "boom"})
			item, _ := p.ByID("a")
			if !item.DownUntil.IsZero() || len(item.ModelDownUntil) != 0 {
				t.Fatalf("%s without a model parked the account: %+v", kind, item)
			}
			if picked, ok := p.PickRoute(RouteQuery{PublicModel: "glm-5.3"}); !ok || picked.ID != "a" {
				t.Fatalf("%s without a model must stay routable, got %+v ok=%v", kind, picked, ok)
			}
			if scope := Decide(Classified{Kind: kind, Cooldown: time.Hour}, true, 1).Scope; scope != CoolScopeNone {
				t.Fatalf("%s Decide scope=%q want none", kind, scope)
			}
		})
	}
}

// The end-to-end routing consequence: a model 429 on account A sends that model
// to B while A keeps serving every other model. An auth failure on A removes A
// from every model's candidate set.
func TestModelFailureSkipsOnlyThatModelAcrossAccounts(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "qoder", Models: []string{"glm-5.3", "deepseek-v4-flash"}})
	p.Upsert(Item{ID: "b", Provider: "qoder", Models: []string{"glm-5.3", "deepseek-v4-flash"}})

	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "glm-5.3", Cooldown: time.Hour, Failover: true, Message: "429"})
	if picked, ok := p.PickRoute(RouteQuery{PublicModel: "glm-5.3"}); !ok || picked.ID != "b" {
		t.Fatalf("cooled model must fail over to the peer, got %+v ok=%v", picked, ok)
	}
	if picked, ok := p.PickRoute(RouteQuery{PublicModel: "deepseek-v4-flash"}); !ok || picked.ID != "a" {
		t.Fatalf("sibling model must stay on the account, got %+v ok=%v", picked, ok)
	}

	p.MarkClassified("a", Classified{Kind: KindAuth, Cooldown: time.Hour, Failover: true, Message: "401"})
	for _, model := range []string{"glm-5.3", "deepseek-v4-flash"} {
		if picked, ok := p.PickRoute(RouteQuery{PublicModel: model}); !ok || picked.ID != "b" {
			t.Fatalf("auth cooldown must skip the account for %s, got %+v ok=%v", model, picked, ok)
		}
	}
}
