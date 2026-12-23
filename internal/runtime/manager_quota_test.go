package runtime

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/events"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

func TestPersistQuotaForceReadyKeepsUpstreamFacts(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := sqlstore.OpenStore(filepath.Join(dataDir, "quota.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	account, err := store.Create(ctx, accounts.CreateAccount{Name: "forced", Provider: "qoder", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	markerDir := filepath.Join(dataDir, "force-ready")
	if err := os.MkdirAll(markerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(markerDir, account.ID), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	manager := NewManager(ManagerConfig{DataDir: dataDir}, store, nil)
	defer manager.Close()
	ready := true
	manager.Pool().Upsert(executor.Item{
		ID:       account.ID,
		Provider: "qoder",
		Region:   "global",
		Models:   []string{"paid-model"},
		Ready:    &ready,
		Quota:    &QuotaSnapshot{Exceeded: true, Remaining: 0, Percentage: 100, Unit: "credits"},
	})
	stream, cancel := manager.SubscribeEvents(0)
	defer cancel()

	canonical := &QuotaSnapshot{
		Used:       100,
		Total:      100,
		Remaining:  0,
		Percentage: 100,
		Unit:       "credits",
		Exceeded:   true,
		FetchedAt:  "2026-12-23T01:00:00Z",
	}
	before := *canonical
	manager.persistQuota(ctx, account.ID, canonical)

	if !reflect.DeepEqual(canonical, &before) {
		t.Fatalf("persistQuota mutated upstream snapshot: got %+v want %+v", canonical, before)
	}
	item, ok := manager.Pool().ByID(account.ID)
	if !ok {
		t.Fatal("pool item missing")
	}
	if item.Quota != nil {
		t.Errorf("force-ready pool snapshot = %+v, want nil routing image; canonical facts stay in store/events", item.Quota)
	}
	stored, err := store.Get(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored.Quota, canonical) {
		t.Errorf("stored quota = %+v, want canonical %+v", stored.Quota, canonical)
	}
	views, err := manager.Accounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || !reflect.DeepEqual(views[0].Quota, canonical) {
		t.Errorf("console quota = %+v, want canonical %+v", views, canonical)
	}
	if picked, ok := manager.Pool().PickRoute(executor.RouteQuery{PublicModel: "paid-model"}); !ok || picked.ID != account.ID {
		t.Errorf("force-ready route result = %+v ok=%v, want account %s", picked, ok, account.ID)
	}

	var quotaEvent events.Event
	deadline := time.After(time.Second)
	for quotaEvent.Type == "" {
		select {
		case event, open := <-stream:
			if !open {
				t.Fatal("event stream closed before quota event")
			}
			if event.Type == events.TypeQuota {
				quotaEvent = event
			}
		case <-deadline:
			t.Fatal("quota event not published")
		}
	}
	state, ok := quotaEvent.Data.(events.QuotaState)
	if !ok {
		t.Fatalf("quota event data = %#v", quotaEvent.Data)
	}
	if !reflect.DeepEqual(state.Quota, canonical) {
		t.Errorf("event quota = %+v, want canonical %+v", state.Quota, canonical)
	}
}

type singleQuotaProber struct {
	quota *providers.QuotaInfo
}

func (p singleQuotaProber) Probe(context.Context, string) (providers.AccountHealth, error) {
	return providers.AccountHealth{Ready: true}, nil
}

func (p singleQuotaProber) Quota(context.Context, string) (*providers.QuotaInfo, error) {
	return p.quota, nil
}

func TestFetchProviderQuotaPersistsQoderAuxiliaryBuckets(t *testing.T) {
	available := true
	cases := []struct {
		name              string
		info              *providers.QuotaInfo
		wantAddOn         bool
		wantResource      bool
		wantBucketTotal   float64
		wantBucketRemain  float64
		wantBucketPointer bool
	}{
		{
			name: "add-on positive",
			info: &providers.QuotaInfo{
				ProviderID: "qoder", FetchedAt: "2026-12-23T01:00:00Z", Unit: "credits",
				HasAddOn: true, AddOnUsed: 2, AddOnTotal: 12, AddOnRemaining: 10,
				AddOnUnit: "credits", AddOnAvailable: &available,
			},
			wantAddOn: true, wantBucketTotal: 12, wantBucketRemain: 10, wantBucketPointer: true,
		},
		{
			name: "add-on explicit zero",
			info: &providers.QuotaInfo{
				ProviderID: "qoder", FetchedAt: "2026-12-23T01:00:00Z", Unit: "credits", Exceeded: true,
				HasAddOn: true, AddOnUsed: 12, AddOnTotal: 12, AddOnRemaining: 0,
				AddOnUnit: "credits", AddOnAvailable: &available,
			},
			wantAddOn: true, wantBucketTotal: 12, wantBucketRemain: 0, wantBucketPointer: true,
		},
		{
			name: "resource package positive",
			info: &providers.QuotaInfo{
				ProviderID: "qoder", FetchedAt: "2026-12-23T01:00:00Z", Unit: "credits",
				HasResourcePackage: true, ResourcePackageUsed: 4, ResourcePackageTotal: 20, ResourcePackageRemaining: 16,
				ResourcePackageUnit: "credits", ResourcePackageAvailable: &available,
			},
			wantResource: true, wantBucketTotal: 20, wantBucketRemain: 16, wantBucketPointer: true,
		},
		{
			name: "resource package explicit zero",
			info: &providers.QuotaInfo{
				ProviderID: "qoder", FetchedAt: "2026-12-23T01:00:00Z", Unit: "credits", Exceeded: true,
				HasResourcePackage: true, ResourcePackageUsed: 20, ResourcePackageTotal: 20, ResourcePackageRemaining: 0,
				ResourcePackageUnit: "credits", ResourcePackageAvailable: &available,
			},
			wantResource: true, wantBucketTotal: 20, wantBucketRemain: 0, wantBucketPointer: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dataDir := t.TempDir()
			store, err := sqlstore.OpenStore(filepath.Join(dataDir, "quota.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			account, err := store.Create(ctx, accounts.CreateAccount{Name: tc.name, Provider: "qoder", Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			manager := NewManager(ManagerConfig{DataDir: dataDir}, store, nil)
			defer manager.Close()
			manager.Pool().Upsert(executor.Item{ID: account.ID, Provider: "qoder"})

			got, err := manager.fetchProviderQuotaSnapshot(ctx, account.ID, singleQuotaProber{quota: tc.info}, true)
			if err != nil {
				t.Fatal(err)
			}
			if got == nil {
				t.Fatal("auxiliary-only Qoder quota was discarded")
			}
			stored, err := store.Get(ctx, account.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stored.Quota, got) {
				t.Fatalf("stored quota = %+v, fetched %+v", stored.Quota, got)
			}
			if got.HasAddOn != tc.wantAddOn || got.HasResourcePackage != tc.wantResource {
				t.Fatalf("bucket presence add-on=%v resource=%v, want add-on=%v resource=%v", got.HasAddOn, got.HasResourcePackage, tc.wantAddOn, tc.wantResource)
			}
			if tc.wantAddOn {
				if got.AddOnTotal != tc.wantBucketTotal || got.AddOnRemaining != tc.wantBucketRemain || got.AddOnAvailable == nil || *got.AddOnAvailable != tc.wantBucketPointer {
					t.Fatalf("add-on bucket = %+v", got)
				}
			}
			if tc.wantResource {
				if got.ResourcePackageTotal != tc.wantBucketTotal || got.ResourcePackageRemaining != tc.wantBucketRemain || got.ResourcePackageAvailable == nil || *got.ResourcePackageAvailable != tc.wantBucketPointer {
					t.Fatalf("resource package bucket = %+v", got)
				}
			}
		})
	}
}
