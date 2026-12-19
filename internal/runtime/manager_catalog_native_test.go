package runtime_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	accountruntime "github.com/caigee-cmd/cli2api/internal/runtime"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

type staticCatalogProvider struct {
	models []providers.ModelInfo
}

func (p staticCatalogProvider) Models(context.Context, string) ([]providers.ModelInfo, error) {
	return p.models, nil
}

// TestInProcessCatalogRefreshPopulatesNativeModelMap guards the in-process
// catalog write path: a public model id whose upstream key differs (Qoder's
// mapped_key) must populate NativeModels, otherwise dispatch sends the public
// spelling instead of the native key.
func TestInProcessCatalogRefreshPopulatesNativeModelMap(t *testing.T) {
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	manager := accountruntime.NewManager(accountruntime.ManagerConfig{DataDir: t.TempDir()}, store, &fakeStarter{})
	defer manager.Close()

	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{
		ID: "trae",
		Models: staticCatalogProvider{models: []providers.ModelInfo{
			{PublicModel: "glm-5.3", NativeModel: "gmodel", DisplayName: "GLM-5.3"},
			{PublicModel: "same-model", NativeModel: "same-model"},
		}},
	})
	manager.SetProviders(registry)
	manager.Pool().Upsert(executor.Item{
		ID: "acc-inproc", Provider: "trae", Region: "cn", Runtime: string(providers.RuntimeInProcess),
		Models: []string{},
	})
	if err := manager.RefreshAccountCatalogs(ctx, []string{"acc-inproc"}); err != nil {
		t.Fatalf("refresh catalog: %v", err)
	}
	item, ok := manager.Pool().ByID("acc-inproc")
	if !ok {
		t.Fatal("pool item missing")
	}
	if item.NativeModels["glm-5.3"] != "gmodel" {
		t.Fatalf("NativeModels = %#v, want glm-5.3 -> gmodel", item.NativeModels)
	}
	if got := executor.NativeModelID(item, "glm-5.3"); got != "gmodel" {
		t.Fatalf("NativeModelID = %q, want gmodel", got)
	}
	if _, self := item.NativeModels["same-model"]; self {
		t.Fatalf("self mapping kept: %#v", item.NativeModels)
	}
}
