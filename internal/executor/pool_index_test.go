package executor

import (
	"fmt"
	"testing"
)

func TestPoolByIDIndexStaysConsistentAcrossUpsertAndRemove(t *testing.T) {
	p := NewPool(nil, nil)
	for i := 0; i < 5; i++ {
		p.Upsert(Item{ID: fmt.Sprintf("acc-%d", i), Provider: "qoder"})
	}
	if item, ok := p.ByID("acc-2"); !ok || item.ID != "acc-2" {
		t.Fatalf("ByID before remove: %+v ok=%v", item, ok)
	}
	p.Remove("acc-1")
	// Every surviving item must resolve to its own row after the shift.
	for _, id := range []string{"acc-0", "acc-2", "acc-3", "acc-4"} {
		if item, ok := p.ByID(id); !ok || item.ID != id {
			t.Fatalf("ByID(%q) after remove: %+v ok=%v", id, item, ok)
		}
	}
	if _, ok := p.ByID("acc-1"); ok {
		t.Fatal("removed account still resolvable")
	}
	p.Upsert(Item{ID: "acc-9", Provider: "qoder"})
	if item, ok := p.ByID("acc-9"); !ok || item.ID != "acc-9" {
		t.Fatalf("ByID appended: %+v ok=%v", item, ok)
	}
	if !p.Acquire("acc-9") {
		t.Fatal("Acquire on indexed account failed")
	}
	p.Release("acc-9")
	if item, _ := p.ByID("acc-9"); item.InFlight != 0 {
		t.Fatalf("in-flight leaked: %d", item.InFlight)
	}
}
