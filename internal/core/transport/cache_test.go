package transport

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
)

func TestTransportCache(t *testing.T) {
	var cache TransportCache

	first, err := cache.Get("http://proxy.example:8080")
	if err != nil || first == nil {
		t.Fatalf("first Get = %#v err=%v", first, err)
	}
	second, err := cache.Get("http://proxy.example:8080")
	if err != nil || second != first {
		t.Fatalf("same URL was not reused: %#v vs %#v err=%v", first, second, err)
	}
	// Whitespace is normalized before keying.
	third, err := cache.Get("  http://proxy.example:8080  ")
	if err != nil || third != first {
		t.Fatalf("trimmed URL was not reused: %#v vs %#v err=%v", first, third, err)
	}

	other, err := cache.Get("http://other.example:8080")
	if err != nil || other == nil || other == first {
		t.Fatalf("distinct URL shared a transport: %#v vs %#v err=%v", first, other, err)
	}

	// Empty value means "inherit": no transport, and the default stays usable.
	empty, err := cache.Get("   ")
	if err != nil || empty != nil {
		t.Fatalf("empty Get = %#v err=%v, want nil", empty, err)
	}
}

func TestTransportCacheEvictsOldestAtCapacity(t *testing.T) {
	var cache TransportCache

	first, err := cache.Get("http://proxy0.example:8080")
	if err != nil || first == nil {
		t.Fatalf("seed Get = %#v err=%v", first, err)
	}
	for i := 1; i <= maxCachedTransports; i++ {
		raw := fmt.Sprintf("http://proxy%d.example:8080", i)
		if _, err := cache.Get(raw); err != nil {
			t.Fatalf("Get(%q): %v", raw, err)
		}
	}

	// The cache filled to capacity, then overflowed by one: the oldest entry
	// (proxy0) must be dropped to keep the map bounded.
	if len(cache.transports) != maxCachedTransports {
		t.Fatalf("cache size = %d, want %d", len(cache.transports), maxCachedTransports)
	}
	if _, ok := cache.transports["http://proxy0.example:8080"]; ok {
		t.Fatal("least-recently-used transport was not evicted")
	}
	rebuilt, err := cache.Get("http://proxy0.example:8080")
	if err != nil || rebuilt == nil || rebuilt == first {
		t.Fatalf("evicted transport was not rebuilt: %#v vs %#v err=%v", rebuilt, first, err)
	}
}

func TestTransportCacheGetPromotesRecency(t *testing.T) {
	var cache TransportCache

	for i := 0; i < maxCachedTransports; i++ {
		raw := fmt.Sprintf("http://proxy%d.example:8080", i)
		if _, err := cache.Get(raw); err != nil {
			t.Fatalf("Get(%q): %v", raw, err)
		}
	}

	// Re-reading proxy0 makes it most-recently-used; the next insert must then
	// evict proxy1 (the new LRU) instead of proxy0.
	if _, err := cache.Get("http://proxy0.example:8080"); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Get("http://overflow.example:8080"); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.transports["http://proxy0.example:8080"]; !ok {
		t.Fatal("recently used transport was evicted")
	}
	if _, ok := cache.transports["http://proxy1.example:8080"]; ok {
		t.Fatal("least-recently-used transport was not evicted after promotion")
	}
}

func TestTransportCacheGetInvalidProxyDoesNotCache(t *testing.T) {
	var cache TransportCache
	if _, err := cache.Get("ftp://proxy.example:21"); err == nil {
		t.Fatal("Get accepted an unsupported proxy scheme")
	}
	if len(cache.transports) != 0 {
		t.Fatalf("failed Get polluted the cache: %#v", cache.transports)
	}
}

// Regression: the zero-value cache is usable via Get, so CloseIdleConnections
// must not panic before any Get has lazily initialized order/transports.
func TestTransportCacheCloseIdleConnectionsOnZeroValue(t *testing.T) {
	var cache TransportCache
	cache.CloseIdleConnections() // must not panic

	if _, err := cache.Get("http://proxy.example:8080"); err != nil {
		t.Fatalf("Get: %v", err)
	}
	cache.CloseIdleConnections() // and still safe once populated
}

func TestTransportCacheConcurrentGet(t *testing.T) {
	var cache TransportCache

	const workers = 32
	transports := make([]*http.Transport, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(i int) {
			defer wg.Done()
			got, err := cache.Get("http://proxy.example:8080")
			if err != nil {
				t.Errorf("Get: %v", err)
				return
			}
			transports[i] = got
		}(i)
	}
	wg.Wait()

	for i, got := range transports {
		if got == nil || got != transports[0] {
			t.Fatalf("concurrent Get[%d] did not reuse the single transport", i)
		}
	}
}
