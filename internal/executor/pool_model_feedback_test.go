package executor

import (
	"testing"
	"time"
)

func TestRemoveModelRejectsUnknownCatalogOnlyForThatAccountAndModel(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "rejected"})
	p.Upsert(Item{ID: "other"})

	p.RemoveModel("rejected", "Model-A")

	modelA := RouteQuery{PublicModel: "model-a"}
	if got, found, reserved := p.ReserveRoute(modelA); !found || !reserved || got.ID != "other" {
		t.Fatalf("rejected account re-entered unknown-catalog route: got=%+v found=%v", got, found)
	} else {
		p.Release(got.ID)
	}

	modelB := RouteQuery{PublicModel: "model-b", PreferAccount: "rejected"}
	if got, found, reserved := p.ReserveRoute(modelB); !found || !reserved || got.ID != "rejected" {
		t.Fatalf("rejection for model-a blocked unrelated model-b: got=%+v found=%v", got, found)
	} else {
		p.Release(got.ID)
	}
	for _, item := range p.Items() {
		if item.ID == "rejected" && (ItemHasModel(item, "model-a") || ItemCouldServeModel(item, "model-a")) {
			t.Fatal("rejected account still reports model-a as routable or potentially routable")
		}
	}
}

func TestRemoveModelPreventsLateSuccessFromRestoringProof(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Models: []string{"model-a"}})
	selected := reservePoolItem(t, p, RouteQuery{PublicModel: "model-a"}, "a")
	p.RemoveModel("a", "model-a")
	p.markRouteOK(selected, "model-a")
	p.Release(selected.ID)

	got, _ := p.ByID("a")
	if itemHasProvenModel(got, "model-a") || ItemHasModel(got, "model-a") {
		t.Fatalf("late success restored explicitly rejected model: %+v", got)
	}
}

func TestRemoveModelDoesNotInvalidateOtherModelSuccess(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", ModelDownUntil: map[string]time.Time{"model-c": time.Now().Add(time.Hour)}})
	selected := reservePoolItem(t, p, RouteQuery{PublicModel: "model-b"}, "a")
	p.RemoveModel("a", "model-a")
	p.markRouteOK(selected, "model-b")
	p.Release(selected.ID)

	got, _ := p.ByID("a")
	if !itemHasProvenModel(got, "model-b") {
		t.Fatalf("rejecting model-a discarded an in-flight model-b success: %+v", got)
	}
	if got.ModelDownUntil["model-c"].IsZero() {
		t.Fatalf("rejecting model-a cleared model-c cooldown: %+v", got.ModelDownUntil)
	}
}

func TestSuccessfulCatalogRefreshRecoversRejectedModel(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a"})
	oldRequest := reservePoolItem(t, p, RouteQuery{PublicModel: "model-a"}, "a")
	p.RemoveModel("a", "model-a")
	firstVersion, _ := p.ByID("a")
	firstRevision := modelFeedbackVersion(firstVersion, "model-a")
	p.Upsert(Item{ID: "a"})
	p.RemoveModel("a", "MODEL-A")
	secondVersion, _ := p.ByID("a")
	secondRevision := modelFeedbackVersion(secondVersion, "model-a")
	if secondRevision <= firstRevision {
		t.Fatalf("repeated removal did not advance the model revision: first=%d second=%d", firstRevision, secondRevision)
	}
	p.Upsert(Item{ID: "a"})
	if _, found, reserved := p.ReserveRoute(RouteQuery{PublicModel: "model-a"}); found || reserved {
		t.Fatal("explicitly rejected unknown-catalog model remained routable before refresh")
	}

	p.MergeModels("a", []string{"model-a"})
	got, _ := p.ByID("a")
	if !ItemCouldServeModel(got, "model-a") {
		t.Fatal("successful catalog refresh did not restore model capability")
	}
	p.markRouteOK(oldRequest, "model-a")
	got, _ = p.ByID("a")
	if itemHasProvenModel(got, "model-a") {
		t.Fatal("late success from before rejection restored proof after catalog recovery")
	}
	current := reservePoolItem(t, p, RouteQuery{PublicModel: "model-a"}, "a")
	p.markRouteOK(current, "model-a")
	p.Release(current.ID)
	got, _ = p.ByID("a")
	if !itemHasProvenModel(got, "model-a") {
		t.Fatalf("new success after catalog recovery was not accepted: %+v", got)
	}
}

func TestRejectedModelStateExpiresAndStaysBounded(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a"})
	p.RemoveModel("a", "model-a")
	p.mu.Lock()
	state := p.items[0].modelFeedback["model-a"]
	state.rejectedUntil = time.Now().Add(-time.Second)
	p.items[0].modelFeedback["model-a"] = state
	p.mu.Unlock()
	if got, found, reserved := p.ReserveRoute(RouteQuery{PublicModel: "model-a"}); !found || !reserved || got.ID != "a" {
		t.Fatalf("expired rejection did not become routable: got=%+v found=%v reserved=%v", got, found, reserved)
	}
	p.Release("a")

	for i := 0; i < maxModelFeedbackPerItem+10; i++ {
		p.RemoveModel("a", "model-"+itoa(i))
	}
	items := p.Items()
	if len(items) != 1 || len(items[0].modelFeedback) > maxModelFeedbackPerItem {
		t.Fatalf("model feedback state exceeded per-account cap: items=%d states=%d cap=%d", len(items), len(items[0].modelFeedback), maxModelFeedbackPerItem)
	}
	latest := "model-" + itoa(maxModelFeedbackPerItem+9)
	if !modelRejected(items[0], latest, time.Now()) || ItemCouldServeModel(items[0], latest) {
		t.Fatal("capacity eviction lost the most recent explicit rejection")
	}
}
