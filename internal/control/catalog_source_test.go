package control

import (
	"context"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestProviderModelEntryCarriesDeclaredImageSupport(t *testing.T) {
	vision := ProviderModelEntry(providers.ModelInfo{
		NativeModel: "deepseek-v4.1-flash", PublicModel: "deepseek-v4.1-flash",
		Capabilities: providers.ModelCapabilities{Images: true},
	}, "workbuddy")
	if vision["supports_images"] != true {
		t.Fatalf("declared vision model should carry supports_images=true: %v", vision)
	}
	textOnly := ProviderModelEntry(providers.ModelInfo{
		NativeModel: "deepseek-v3.2", PublicModel: "deepseek-v3.2",
		Capabilities: providers.ModelCapabilities{Images: false},
	}, "workbuddy")
	if _, present := textOnly["supports_images"]; present {
		t.Fatalf("undeclared image support must stay absent: %v", textOnly)
	}
	if mergedCaps := ModelCapabilitiesEntry(providers.ModelInfo{
		Capabilities: providers.ModelCapabilities{Images: true},
	}); mergedCaps["supports_images"] != true {
		t.Fatalf("merge capabilities should carry supports_images=true: %v", mergedCaps)
	}
	if mergedCaps := ModelCapabilitiesEntry(providers.ModelInfo{
		Capabilities: providers.ModelCapabilities{Images: false},
	}); mergedCaps["supports_images"] != false {
		t.Fatalf("merge view must state an explicit false, not omit it: %v", mergedCaps)
	}
}

func TestFilterModelsByAccountAllowDropsModelsNoGrantedAccountServes(t *testing.T) {
	models := []map[string]any{
		{"id": "glm-5.2", "provider": "qoder", "regions": []string{"global"}},
		{"id": "kimi-k2.6", "provider": "qoder", "regions": []string{"global"}},
		{"id": "qoder/deepseek-v4", "provider": "qoder", "regions": []string{"cn"}},
		{"id": "trae-only", "provider": "trae", "regions": []string{"cn"}},
	}
	pool := []AccountModelAllow{
		{Provider: "qoder", Region: "global", ModelsRestricted: true, EnabledModels: []string{"glm-5.2"}},
		{Provider: "qoder", Region: "cn", ModelsRestricted: true, EnabledModels: []string{"glm-5.2"}},
		{Provider: "trae", Region: "cn"},
	}
	key := auth.Identity{Kind: auth.KindKey, AllowedProviders: []string{"qoder"}}
	filtered := FilterModelsByAccountAllow(models, key, pool)
	if len(filtered) != 1 || filtered[0]["id"] != "glm-5.2" {
		t.Fatalf("qoder key filtered=%v", filtered)
	}

	// One unrestricted account of the same provider keeps the whole catalog,
	// and an empty pool (tests, pool not yet reported) changes nothing.
	open := []AccountModelAllow{{Provider: "qoder", Region: "global"}}
	// The CN-only entry stays hidden: this account does not cover that region.
	if n := len(FilterModelsByAccountAllow(models, key, open)); n != 2 {
		t.Fatalf("unrestricted qoder account hid models: %d", n)
	}
	if n := len(FilterModelsByAccountAllow(models, key, nil)); n != len(models) {
		t.Fatalf("empty pool filtered %d of %d", n, len(models))
	}
}

func TestFilterModelsByAccountAllowHonorsAuto(t *testing.T) {
	models := []map[string]any{
		{"id": "auto", "provider": "qoder", "regions": []string{"cn"}},
		{"id": "deepseek-flash", "provider": "qoder", "regions": []string{"cn"}},
		{"id": "glm-5.3-flash", "provider": "qoder", "regions": []string{"cn"}},
	}
	key := auth.Identity{Kind: auth.KindKey, AllowedProviders: []string{"qoder"}}
	ids := func(filtered []map[string]any) map[string]bool {
		seen := map[string]bool{}
		for _, model := range filtered {
			id, _ := model["id"].(string)
			seen[id] = true
		}
		return seen
	}

	restricted := []AccountModelAllow{{
		Provider: "qoder", Region: "cn", ModelsRestricted: true,
		EnabledModels: []string{"deepseek-flash", "glm-5.3-flash"},
	}}
	got := FilterModelsByAccountAllow(models, key, restricted)
	if len(got) != 2 || ids(got)["auto"] || !ids(got)["deepseek-flash"] || !ids(got)["glm-5.3-flash"] {
		t.Fatalf("restricted auto leaked: %v", ids(got))
	}

	autoEnabled := []AccountModelAllow{{
		Provider: "qoder", Region: "cn", ModelsRestricted: true,
		EnabledModels: []string{"deepseek-flash", "auto"},
	}}
	if got := ids(FilterModelsByAccountAllow(models, key, autoEnabled)); !got["auto"] || !got["deepseek-flash"] || got["glm-5.3-flash"] {
		t.Fatalf("enabled auto filtered: %v", got)
	}

	unrestricted := []AccountModelAllow{{Provider: "qoder", Region: "cn"}}
	if got := ids(FilterModelsByAccountAllow(models, key, unrestricted)); len(got) != 3 || !got["auto"] {
		t.Fatalf("unrestricted auto hidden: %v", got)
	}
}

func TestEnsureProvenModelsAddsMissingCatalogEntry(t *testing.T) {
	models := []map[string]any{{"id": "real", "provider": "qoder"}}
	pool := []AccountModelAllow{{
		Provider: "qoder", Region: "global",
		ProvenModels: []string{"real", "proven-only"},
	}}
	got := EnsureProvenModels(models, pool)
	keys := func(list []map[string]any) map[string]bool {
		out := map[string]bool{}
		for _, entry := range list {
			id, _ := entry["id"].(string)
			out[id] = true
		}
		return out
	}
	if len(got) != 2 || !keys(got)["proven-only"] {
		t.Fatalf("proven coverage = %v", keys(got))
	}
}

func TestAggregationOnlyKeyKeepsMemberCatalogRows(t *testing.T) {
	models := []map[string]any{
		{"id": "glm-5.2", "provider": "qoder", "regions": []string{"global"}},
		{"id": "glm-5.3", "provider": "workbuddy", "regions": []string{"cn"}},
	}
	pool := []AccountModelAllow{
		{Provider: "qoder", Region: "global", ModelsRestricted: true, EnabledModels: []string{"glm-5.2"}},
		{Provider: "workbuddy", Region: "cn", ModelsRestricted: true, EnabledModels: []string{"glm-5.3"}},
	}
	identity := auth.Identity{Kind: auth.KindKey, AllowedProviders: []string{"aggregation"}, ModelAggregation: true}
	visible := FilterModelsByAccountAllow(models, identity, pool)
	visible = FilterModelsForIdentity(identity, visible)
	if len(visible) != 2 {
		t.Fatalf("aggregation-only key lost its member rows: %#v", visible)
	}
	list := aggregationCatalogLister{{
		ID: "pool", Name: "Pool", Enabled: true,
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "glm-5.2"}},
	}}
	got := MergeAggregationModels(context.Background(), list, visible)
	if aggregationTestEntry(got, "pool") == nil {
		t.Fatalf("logical model was hidden from its own key: %#v", got)
	}
	if aggregationTestEntry(got, "glm-5.2") != nil {
		t.Fatalf("member row leaked beside the logical model: %#v", got)
	}
}

func TestFilterModelsForIdentityDropsDisallowedProviderAndRegion(t *testing.T) {
	models := []map[string]any{
		{"id": "glm-5.2", "provider": "qoder", "regions": []string{"cn"}},
		{"id": "deepseek", "provider": "workbuddy", "regions": []string{"cn"}},
		{"id": "global-only", "provider": "workbuddy", "regions": []string{"global"}},
	}
	filtered := FilterModelsForIdentity(auth.Identity{Kind: auth.KindKey, AllowedProviders: []string{"workbuddy:cn"}}, models)
	if len(filtered) != 1 || filtered[0]["id"] != "deepseek" {
		t.Fatalf("filtered=%v", filtered)
	}
}

func TestDecorateModelsWithContextAppliesTraeMaxMode(t *testing.T) {
	store := newFakeStore(&callLog{})
	store.providerSetting.MaxMode = true
	models := DecorateModelsWithContext(context.Background(), NewSettings(store), []map[string]any{
		{
			"id": "glm-5.2", "provider": "trae",
			"catalog_context_length": 128000, "catalog_context_length_max": 256000,
			"supports_max_mode": true, "reasoning_default": "medium",
		},
		{"id": "glm-5.2", "provider": "qoder", "catalog_context_length": 180000},
	})
	if len(models) != 2 {
		t.Fatalf("models=%v", models)
	}
	if models[0]["max_mode"] != true || models[0]["context_length"] != 256000 || models[0]["context_custom"] != true {
		t.Fatalf("trae decorate=%v", models[0])
	}
	if models[1]["context_length"] != 180000 || models[1]["context_editable"] != true {
		t.Fatalf("qoder decorate=%v", models[1])
	}
}

func TestDecorateProviderSettingsRestoresDefaultReasoningState(test *testing.T) {
	for _, provider := range []string{"trae", "workbuddy", "kimi", "codearts"} {
		test.Run(provider, func(test *testing.T) {
			services, _, _, _ := newTestServices()
			source := []map[string]any{{
				"id": "glm-5.2", "provider": provider, "reasoning_default": "medium",
				"catalog_context_length": 200000,
			}}
			for _, effort := range []string{"high", "medium", ""} {
				if _, err := services.Settings.UpdateModelSetting(context.Background(), provider, "glm-5.2", nil, ProviderModelSettingPatch{ReasoningEffort: &effort}); err != nil {
					test.Fatal(err)
				}
				for refresh := 0; refresh < 2; refresh++ {
					models := DecorateModelsWithContext(context.Background(), services.Settings, source)
					wantEffort := effort
					if wantEffort == "" {
						wantEffort = "medium"
					}
					if models[0]["reasoning_effort"] != wantEffort || models[0]["context_custom"] != (effort == "high") {
						test.Fatalf("effort=%q refresh=%d model=%v", effort, refresh, models[0])
					}
				}
			}
			if _, mutated := source[0]["context_custom"]; mutated {
				test.Fatal("catalog source was mutated")
			}
		})
	}
}

func TestDecorateProviderSettingsUsesEffectiveMaxMode(test *testing.T) {
	for _, scenario := range []struct {
		name, provider string
		supportsMax    bool
		wantCustom     bool
	}{
		{"supported", "trae", true, true},
		{"unsupported", "trae", false, false},
		{"workbuddy", "workbuddy", true, false},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			store := newFakeStore(&callLog{})
			store.providerSetting = accounts.ProviderModelSetting{MaxMode: true, ReasoningEffort: "medium"}
			entry := map[string]any{
				"id": "glm-5.2", "provider": scenario.provider, "reasoning_default": "medium",
				"supports_max_mode": scenario.supportsMax,
			}
			// A real Max tier backs the "supported" case; without it the toggle
			// would be a no-op and must not be surfaced.
			if scenario.supportsMax {
				entry["catalog_context_length"] = 200000
				entry["catalog_context_length_max"] = 1000000
			}
			models := DecorateModelsWithContext(context.Background(), NewSettings(store), []map[string]any{entry})
			if models[0]["context_custom"] != scenario.wantCustom || models[0]["max_mode"] != scenario.wantCustom {
				test.Fatalf("model=%v", models[0])
			}
		})
	}
}

// A model tagged with upstream's v2_max_mode_enabled but carrying no larger
// window and no larger ceilings has no real Max tier: the toggle must be hidden
// (supports_max_mode=false) rather than offered as a no-op.
func TestDecorateHidesMaxModeWithoutRealTier(test *testing.T) {
	store := newFakeStore(&callLog{})
	store.providerSetting = accounts.ProviderModelSetting{MaxMode: true}
	models := DecorateModelsWithContext(context.Background(), NewSettings(store), []map[string]any{{
		"id": "kimi-k2.7-code", "provider": "trae",
		"catalog_context_length": 200000, "supports_max_mode": true,
	}})
	if models[0]["supports_max_mode"] != false || models[0]["max_mode"] != false {
		test.Fatalf("no-op toggle leaked: %v", models[0])
	}
}

// A ceiling-only Max tier (a larger prompt/output limit but the same window) is
// still a real tier and must keep the toggle.
func TestDecorateKeepsMaxModeForCeilingOnlyTier(test *testing.T) {
	store := newFakeStore(&callLog{})
	models := DecorateModelsWithContext(context.Background(), NewSettings(store), []map[string]any{{
		"id": "glm-5.3", "provider": "trae",
		"catalog_context_length": 200000, "max_output_tokens": 16000,
		"max_output_tokens_max": 64000, "supports_max_mode": true,
	}})
	if models[0]["supports_max_mode"] != true {
		test.Fatalf("ceiling-only tier dropped: %v", models[0])
	}
}

// The Trae max-mode toggle switches the window server-side, but the prompt and
// output ceilings stay at their catalog defaults; the console resolves the Max
// tier from *_max at render time. This keeps the toggle reversible: turning max
// mode off must never leave a mutated Max ceiling behind.
func TestDecorateTraeMaxModeSwitchesWindowNotCeilings(t *testing.T) {
	entry := map[string]any{
		"id": "glm-5.3", "provider": "trae",
		"catalog_context_length": 200000, "catalog_context_length_max": 1000000,
		"prompt_max_tokens": 168000, "max_output_tokens": 32000,
		"prompt_max_tokens_max": 936000, "max_output_tokens_max": 64000,
		"supports_max_mode": true, "reasoning_default": "high",
	}
	// max_mode off -> default window, ceilings at baseline.
	store := newFakeStore(&callLog{})
	off := DecorateModelsWithContext(context.Background(), NewSettings(store), []map[string]any{cloneMap(entry)})
	if off[0]["context_length"] != 200000 || off[0]["prompt_max_tokens"] != 168000 || off[0]["max_output_tokens"] != 32000 {
		t.Fatalf("off tier=%v", off[0])
	}
	// max_mode on -> max window; ceilings stay at baseline (frontend picks *_max).
	storeOn := newFakeStore(&callLog{})
	storeOn.providerSetting.MaxMode = true
	on := DecorateModelsWithContext(context.Background(), NewSettings(storeOn), []map[string]any{cloneMap(entry)})
	if on[0]["context_length"] != 1000000 {
		t.Fatalf("on window=%v", on[0])
	}
	if on[0]["prompt_max_tokens"] != 168000 || on[0]["max_output_tokens"] != 32000 {
		t.Fatalf("ceilings must stay at baseline: %v", on[0])
	}
	if on[0]["prompt_max_tokens_max"] != 936000 || on[0]["max_output_tokens_max"] != 64000 {
		t.Fatalf("max tier must remain available: %v", on[0])
	}
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func TestDecorateModelsWithContextQoderMaxMode(t *testing.T) {
	store := newFakeStore(&callLog{})
	settings := NewSettings(store)
	entry := map[string]any{
		"id": "qwen3.8-max", "provider": "qoder",
		"catalog_context_length": 200000, "catalog_context_length_max": 1000000,
	}

	off := DecorateModelsWithContext(context.Background(), settings, []map[string]any{cloneMap(entry)})[0]
	if off["supports_max_mode"] != true || off["max_mode"] != false || off["context_length"] != 200000 {
		t.Fatalf("qoder max off = %v", off)
	}

	// Toggle on sends the target window (the frontend has it from the catalog).
	on := true
	maxWindow := 1000000
	if _, err := settings.UpdateModelSetting(context.Background(), "qoder", "qwen3.8-max", &maxWindow, ProviderModelSettingPatch{MaxMode: &on}); err != nil {
		t.Fatal(err)
	}
	decorated := DecorateModelsWithContext(context.Background(), settings, []map[string]any{cloneMap(entry)})[0]
	if decorated["max_mode"] != true || decorated["context_length"] != 1000000 || decorated["context_custom"] != true {
		t.Fatalf("qoder max on = %v", decorated)
	}
}
