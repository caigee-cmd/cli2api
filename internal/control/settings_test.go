package control

import (
	"context"
	"errors"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestModelContextPolicy(t *testing.T) {
	for _, tt := range []struct {
		model, key string
		context    int
	}{
		{"", "", 180000},
		{" \t", "", 180000},
		{"auto", "auto", 180000},
		{" MINIMAX_M3 ", "minimax-m3", 1000000},
		{"MiniMax M3", "minimax-m3", 1000000},
		{" GLM_5.2 ", "glm-5.2", 180000},
	} {
		t.Run(tt.model, func(t *testing.T) {
			if got := ModelContextKey(tt.model); got != tt.key {
				t.Fatalf("key=%q want %q", got, tt.key)
			}
			if got := DefaultContextForModel(tt.model); got != tt.context {
				t.Fatalf("context=%d want %d", got, tt.context)
			}
		})
	}
}

func TestUpdateProviderModelSettingRejectsWorkBuddyMaxMode(t *testing.T) {
	svc, _, _, _ := newTestServices()
	on := true
	_, err := svc.Settings.UpdateProviderModelSetting(context.Background(), "workbuddy", "glm-5.3", ProviderModelSettingPatch{MaxMode: &on})
	var op *OperationError
	if !errors.As(err, &op) || op.Code != "invalid_request" {
		t.Fatalf("err=%v", err)
	}
}

func TestUpdateProviderModelSettingReadFailureIsBusinessError(t *testing.T) {
	svc, _, store, _ := newTestServices()
	store.getErr = errors.New("db read failed")
	on := true
	_, err := svc.Settings.UpdateProviderModelSetting(context.Background(), "trae", "glm-5.3", ProviderModelSettingPatch{MaxMode: &on})
	var op *OperationError
	if !errors.As(err, &op) || op.Code != "model_setting_failed" {
		t.Fatalf("err=%v", err)
	}
}

func TestUpdateProviderModelSettingWriteFailureIsBusinessError(t *testing.T) {
	svc, _, store, _ := newTestServices()
	store.updateErr = errors.New("db write failed")
	on := true
	_, err := svc.Settings.UpdateProviderModelSetting(context.Background(), "trae", "glm-5.3", ProviderModelSettingPatch{MaxMode: &on})
	var op *OperationError
	if !errors.As(err, &op) || op.Code != "model_setting_failed" {
		t.Fatalf("err=%v", err)
	}
}

func TestUpdateProviderModelSettingMergesPatch(t *testing.T) {
	svc, _, store, _ := newTestServices()
	store.providerSetting.ReasoningEffort = "high"
	on := true
	effort := "low"
	got, err := svc.Settings.UpdateProviderModelSetting(context.Background(), "trae", "glm-5.3", ProviderModelSettingPatch{
		MaxMode: &on, ReasoningEffort: &effort,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !got.MaxMode || got.ReasoningEffort != "low" {
		t.Fatalf("got=%+v", got)
	}
}

func TestReadAndUpdateModelSetting(t *testing.T) {
	svc, _, store, _ := newTestServices()
	got, err := svc.Settings.ReadModelSetting(context.Background(), "qoder", "glm-5.2")
	if err != nil || got.ContextLength != 180000 || got.ContextCustom {
		t.Fatalf("default=%+v err=%v", got, err)
	}
	length := 250000
	got, err = svc.Settings.UpdateModelSetting(context.Background(), "qoder", "glm-5.2", &length, ProviderModelSettingPatch{})
	if err != nil || got.ContextLength != 250000 || !got.ContextCustom {
		t.Fatalf("updated=%+v err=%v", got, err)
	}
	clear := 0
	got, err = svc.Settings.UpdateModelSetting(context.Background(), "qoder", "glm-5.2", &clear, ProviderModelSettingPatch{})
	if err != nil || got.ContextLength != 180000 || got.ContextCustom {
		t.Fatalf("cleared=%+v err=%v", got, err)
	}
	on := true
	got, err = svc.Settings.UpdateModelSetting(context.Background(), "trae", "glm-5.2", nil, ProviderModelSettingPatch{MaxMode: &on})
	if err != nil || !got.MaxMode || !got.ContextCustom {
		t.Fatalf("trae=%+v err=%v", got, err)
	}
	store.updateErr = errors.New("db write failed")
	_, err = svc.Settings.UpdateModelSetting(context.Background(), "qoder", "glm-5.2", &length, ProviderModelSettingPatch{})
	var op *OperationError
	if !errors.As(err, &op) || op.Code != "model_setting_failed" {
		t.Fatalf("persist err=%v", err)
	}
}

func TestUpdateModelSettingPersistsKimiReasoningDefault(t *testing.T) {
	svc, _, store, _ := newTestServices()
	effort := "max"
	setting, err := svc.Settings.UpdateModelSetting(context.Background(), "kimi", "kimi-for-coding", nil, ProviderModelSettingPatch{ReasoningEffort: &effort})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if setting.ReasoningEffort != "max" || !setting.ContextCustom {
		t.Fatalf("setting=%+v", setting)
	}
	if store.providerSetting.ReasoningEffort != "max" {
		t.Fatalf("persisted=%+v", store.providerSetting)
	}
	read, err := svc.Settings.ReadModelSetting(context.Background(), "kimi", "kimi-for-coding")
	if err != nil || read.ReasoningEffort != "max" {
		t.Fatalf("read=%+v err=%v", read, err)
	}
}

func TestUpdateModelSettingRejectsKimiMaxMode(t *testing.T) {
	svc, _, _, _ := newTestServices()
	on := true
	_, err := svc.Settings.UpdateModelSetting(context.Background(), "kimi", "kimi-for-coding", nil, ProviderModelSettingPatch{MaxMode: &on})
	var op *OperationError
	if !errors.As(err, &op) || op.Code != "invalid_request" {
		t.Fatalf("err=%v", err)
	}
}

func TestQoderContextToggle(t *testing.T) {
	svc, _, _, _ := newTestServices()
	ctx := context.Background()

	// Default read: no stored override, toggle off.
	got, err := svc.Settings.ReadModelSetting(ctx, "qoder", "glm-5.2")
	if err != nil || got.MaxMode || got.ContextCustom {
		t.Fatalf("default=%+v err=%v", got, err)
	}

	// Turning the toggle on without a catalog bound has no larger tier, so it
	// must not fabricate a max window.
	on := true
	if _, err := svc.Settings.UpdateModelSetting(ctx, "qoder", "glm-5.2", nil, ProviderModelSettingPatch{MaxMode: &on}); err != nil {
		t.Fatalf("toggle on: %v", err)
	}
	got, _ = svc.Settings.ReadModelSetting(ctx, "qoder", "glm-5.2")
	if got.MaxMode {
		t.Fatalf("no catalog max tier must stay off: %+v", got)
	}

	// An explicit window round-trips and reads back as custom.
	length := 250000
	got, err = svc.Settings.UpdateModelSetting(ctx, "qoder", "glm-5.2", &length, ProviderModelSettingPatch{})
	if err != nil || got.ContextLength != 250000 || !got.ContextCustom {
		t.Fatalf("explicit=%+v err=%v", got, err)
	}
	// Clearing removes the override.
	clear := 0
	got, err = svc.Settings.UpdateModelSetting(ctx, "qoder", "glm-5.2", &clear, ProviderModelSettingPatch{})
	if err != nil || got.ContextCustom {
		t.Fatalf("cleared=%+v err=%v", got, err)
	}
}

func TestQoderContextToggleUsesCatalogTierAndKeepsStoredWindow(t *testing.T) {
	svc, _, _, _ := newTestServices()
	ctx := context.Background()
	catalog := NewCatalog(
		func() []AccountModelAllow {
			return []AccountModelAllow{{
				AccountID: "q", Provider: "qoder", Region: "global",
				Catalog: []providers.ModelInfo{{
					PublicModel: "qwen3.8-max", NativeModel: "qwen3.8-max",
					Capabilities: providers.ModelCapabilities{ContextWindow: 200000, ContextWindowMax: 1000000},
				}},
			}}
		},
		nil,
		func() uint64 { return 1 },
	)
	svc.Settings.BindCatalog(catalog)

	read, err := svc.Settings.ReadModelSetting(ctx, "qoder", "qwen3.8-max")
	if err != nil || read.ContextLength != 200000 || read.MaxMode {
		t.Fatalf("default=%+v err=%v", read, err)
	}

	on := true
	got, err := svc.Settings.UpdateModelSetting(ctx, "qoder", "qwen3.8-max", nil, ProviderModelSettingPatch{MaxMode: &on})
	if err != nil || got.ContextLength != 1000000 || !got.MaxMode {
		t.Fatalf("toggle on=%+v err=%v", got, err)
	}

	// An empty catalog has no larger tier. Toggling on must not delete the
	// stored window; it can only mean the catalog is still loading.
	svc.Settings.BindCatalog(NewCatalog(
		func() []AccountModelAllow { return nil },
		nil,
		func() uint64 { return 2 },
	))
	got, err = svc.Settings.UpdateModelSetting(ctx, "qoder", "qwen3.8-max", nil, ProviderModelSettingPatch{MaxMode: &on})
	if err != nil || got.ContextLength != 1000000 {
		t.Fatalf("toggle without tier=%+v err=%v", got, err)
	}
	stored, ok, err := svc.Settings.GetModelContext(ctx, "qwen3.8-max")
	if err != nil || !ok || stored != 1000000 {
		t.Fatalf("stored=%d ok=%v err=%v, want the window preserved", stored, ok, err)
	}
}
