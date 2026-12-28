package runtime

import (
	"testing"
	"time"
)

func TestCatalogFailureBackoffEscalatesAndResets(t *testing.T) {
	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	manager := newCatalogTestManager(&now)

	backoff, level := manager.noteCatalogFailure("acc")
	if backoff != catalogFailureBackoff || level != 1 {
		t.Fatalf("first failure = %s/%d, want %s/1", backoff, level, catalogFailureBackoff)
	}
	if !manager.catalogRefreshBlocked("acc") {
		t.Fatal("first failure must block an immediate retry")
	}
	now = now.Add(catalogFailureBackoff + time.Second)
	if manager.catalogRefreshBlocked("acc") {
		t.Fatal("first backoff should be over")
	}

	backoff, level = manager.noteCatalogFailure("acc")
	if backoff != catalogFailureSecondBackoff || level != 2 {
		t.Fatalf("second failure = %s/%d, want %s/2", backoff, level, catalogFailureSecondBackoff)
	}
	now = now.Add(catalogFailureSecondBackoff - time.Minute)
	if !manager.catalogRefreshBlocked("acc") {
		t.Fatal("second failure must block for the longer window")
	}
	now = now.Add(2 * time.Minute)
	if manager.catalogRefreshBlocked("acc") {
		t.Fatal("second backoff should be over")
	}

	backoff, level = manager.noteCatalogFailure("acc")
	if backoff != catalogFailureMaxBackoff || level != catalogFailureEscalateLevel {
		t.Fatalf("third failure = %s/%d, want %s/%d", backoff, level, catalogFailureMaxBackoff, catalogFailureEscalateLevel)
	}
	// The ladder is capped: a fourth failure keeps the maximum window.
	backoff, level = manager.noteCatalogFailure("acc")
	if backoff != catalogFailureMaxBackoff || level != catalogFailureEscalateLevel+1 {
		t.Fatalf("capped failure = %s/%d, want %s/%d", backoff, level, catalogFailureMaxBackoff, catalogFailureEscalateLevel+1)
	}

	// A successful refresh restarts the ladder from the short window.
	manager.noteCatalogSuccess("acc")
	if manager.catalogRefreshBlocked("acc") {
		t.Fatal("success must clear the retry deadline")
	}
	backoff, level = manager.noteCatalogFailure("acc")
	if backoff != catalogFailureBackoff || level != 1 {
		t.Fatalf("after success = %s/%d, want %s/1", backoff, level, catalogFailureBackoff)
	}
}

func TestCatalogForcedRefreshResetsLevelButKeepsDeadline(t *testing.T) {
	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	manager := newCatalogTestManager(&now)
	manager.noteCatalogFailure("acc")
	manager.noteCatalogFailure("acc")
	if _, level := manager.noteCatalogFailure("acc"); level != catalogFailureEscalateLevel {
		t.Fatalf("level = %d, want %d", level, catalogFailureEscalateLevel)
	}

	manager.resetCatalogFailureLevel("acc")
	if !manager.catalogRefreshBlocked("acc") {
		t.Fatal("resetting the level must not clear an existing deadline")
	}
	backoff, level := manager.noteCatalogFailure("acc")
	if backoff != catalogFailureBackoff || level != 1 {
		t.Fatalf("after reset = %s/%d, want %s/1", backoff, level, catalogFailureBackoff)
	}
}
