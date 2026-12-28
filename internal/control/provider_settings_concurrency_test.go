package control

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/store"
)

// gatedPolicyStore pauses the first GetProviderPolicy call so a concurrency
// test can prove a second Update for the same provider cannot interleave its
// read-modify-write. A second read while the first is paused closes
// secondRead, which fails the serialization assertion.
type gatedPolicyStore struct {
	accounts.AccountStore

	mu         sync.Mutex
	reads      int
	firstRead  chan struct{}
	secondRead chan struct{}
	release    chan struct{}
}

func (g *gatedPolicyStore) GetProviderPolicy(ctx context.Context, provider, region string) (accounts.ProviderPolicy, bool, error) {
	g.mu.Lock()
	g.reads++
	n := g.reads
	g.mu.Unlock()
	switch n {
	case 1:
		close(g.firstRead)
		<-g.release
	case 2:
		close(g.secondRead)
	}
	return g.AccountStore.GetProviderPolicy(ctx, provider, region)
}

func TestProviderSettingsConcurrentUpdatesSerializePerProvider(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenStore(filepath.Join(t.TempDir(), "provider-concurrency.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	account, err := st.Create(ctx, accounts.CreateAccount{
		Name: "trae-1", Provider: "trae", Region: "cn",
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	if err := st.SaveProviderPolicy(ctx, accounts.ProviderPolicy{
		Provider: "trae", Region: "cn",
		ProxyURL: "http://user:initial@example.test:8080",
	}); err != nil {
		t.Fatalf("seed policy: %v", err)
	}

	gated := &gatedPolicyStore{
		AccountStore: st,
		firstRead:    make(chan struct{}),
		secondRead:   make(chan struct{}),
		release:      make(chan struct{}),
	}
	runtime := &providerTestRuntime{store: gated}
	settings := NewProviderSettings(runtime)

	floorA := 5.0
	policyA := accounts.ProviderPolicy{
		Provider: "trae", Region: "cn",
		ProxyURL:    "http://user:proxyA@example.test:8080",
		CreditFloor: &floorA,
	}
	floorB := 9.0
	policyB := accounts.ProviderPolicy{
		Provider: "trae", Region: "cn",
		ProxyURL:    "http://user:proxyB@example.test:8080",
		CreditFloor: &floorB,
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := settings.Update(ctx, policyA); err != nil {
			errs <- err
		}
	}()
	select {
	case <-gated.firstRead:
	case <-time.After(3 * time.Second):
		t.Fatal("first update never reached the store")
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := settings.Update(ctx, policyB); err != nil {
			errs <- err
		}
	}()

	select {
	case <-gated.secondRead:
		close(gated.release)
		t.Fatal("second Update reached the store while the first was still mid-update; per-provider updates are not serialized")
	case <-time.After(150 * time.Millisecond):
		// Expected: the second update is waiting on the provider lock.
	}
	close(gated.release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("update error: %v", err)
	}

	stored, found, err := st.GetProviderPolicy(ctx, "trae", "cn")
	if err != nil || !found {
		t.Fatalf("get policy found=%v err=%v", found, err)
	}
	if stored.ProxyURL != policyB.ProxyURL || stored.CreditFloor == nil || *stored.CreditFloor != floorB {
		t.Fatalf("final policy = %+v, want second update's proxy/floor (lost update)", stored)
	}

	runtime.mu.Lock()
	syncs := append([]providerSync(nil), runtime.syncs...)
	runtime.mu.Unlock()
	if len(syncs) != 2 {
		t.Fatalf("syncs = %d, want 2 (one per serialized update)", len(syncs))
	}
	last := syncs[len(syncs)-1].after
	if last.ID != account.ID || last.ProxyURL != policyB.ProxyURL ||
		last.CreditFloor == nil || *last.CreditFloor != floorB {
		t.Fatalf("last applied account state = %+v, want second update", last)
	}
}
