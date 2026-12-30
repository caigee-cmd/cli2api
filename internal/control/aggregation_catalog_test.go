package control

import (
	"context"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

type aggregationCatalogLister []accounts.Aggregation

func (l aggregationCatalogLister) List(context.Context) ([]accounts.Aggregation, error) {
	return l, nil
}

func TestMergeAggregationModelsOmitsAggregationWithNoVisibleMembers(t *testing.T) {
	models := []map[string]any{{"id": "allowed-model", "provider": "qoder"}}
	list := aggregationCatalogLister{{
		ID: "logical", Name: "Logical", Enabled: true,
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "disabled-model"}},
	}}
	got := MergeAggregationModels(context.Background(), list, models)
	if len(got) != 1 || got[0]["id"] != "allowed-model" {
		t.Fatalf("aggregation with no visible member should be omitted, got %#v", got)
	}
}

func TestMergeAggregationModelsKeepsAggregationWithOneVisibleMember(t *testing.T) {
	models := []map[string]any{{"id": "allowed-model", "provider": "qoder"}}
	list := aggregationCatalogLister{{
		ID: "logical", Name: "Logical", Enabled: true,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Model: "disabled-model"},
			{Provider: "qoder", Model: "allowed-model"},
		},
	}}
	got := MergeAggregationModels(context.Background(), list, models)
	if len(got) != 1 || got[0]["id"] != "logical" {
		t.Fatalf("expected one logical entry, got %#v", got)
	}
	if got[0]["provider"] != "aggregation" {
		t.Fatalf("expected aggregation provider, got %#v", got[0])
	}
}

func TestAggregationKeyModelsUsesConfiguredSetWithoutFullCatalog(t *testing.T) {
	models := []map[string]any{{
		"id": "member-a", "provider": "qoder", "object": "model",
		"catalog_context_length": 200000, "max_output_tokens": 64000,
	}}
	list := aggregationCatalogLister{
		{
			ID: "logical-a", Name: "Logical A", Enabled: true,
			Members: []accounts.AggregationMember{{Provider: "qoder", Model: "member-a"}},
		},
		{
			ID: "logical-b", Name: "Logical B", Enabled: true,
			Members: []accounts.AggregationMember{{Provider: "trae", Model: "member-b"}},
		},
		{
			ID: "logical-off", Name: "Logical Off", Enabled: false,
			Members: []accounts.AggregationMember{{Provider: "qoder", Model: "member-a"}},
		},
	}

	got := AggregationKeyModels(context.Background(), list, models, nil)
	a := aggregationTestEntry(got, "logical-a")
	b := aggregationTestEntry(got, "logical-b")
	if len(got) != 2 || a == nil || b == nil {
		t.Fatalf("configured aggregation set = %#v, want logical-a and logical-b", got)
	}
	if aggregationTestEntry(got, "logical-off") != nil {
		t.Fatalf("disabled aggregation leaked: %#v", got)
	}
	if a["catalog_context_length"] != 200000 || a["max_output_tokens"] != 64000 {
		t.Fatalf("visible member capabilities were not applied: %#v", a)
	}
	if b["supports_images"] != false || b["can_disable_thinking"] != nil {
		t.Fatalf("missing catalog must not invent member capabilities: %#v", b)
	}
}

func TestAggregationCapabilitiesRequireCatalogCoverageOfGrantedMembers(t *testing.T) {
	models := []map[string]any{{
		"id": "visible", "provider": "workbuddy", "region": "cn",
		"catalog_context_length": 200000, "max_output_tokens": 4096,
		"supports_images": true, "reasoning_options": []string{"high"},
	}}
	list := aggregationCatalogLister{{
		ID: "logical", Name: "Logical", Enabled: true,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Model: "visible"},
			{Provider: "workbuddy", Region: "global", Model: "pending"},
		},
	}}
	for _, got := range [][]map[string]any{
		MergeAggregationModels(context.Background(), list, models),
		AggregationKeyModels(context.Background(), list, models, nil),
	} {
		entry := aggregationTestEntry(got, "logical")
		if entry == nil {
			t.Fatal("partial catalog hid the logical model")
		}
		if entry["max_output_tokens"] != nil || entry["catalog_context_length"] != nil ||
			entry["supports_images"] != false || entry["reasoning_options"] != nil {
			t.Fatalf("partial catalog advertised capabilities for the whole group: %#v", entry)
		}
	}

	got := AggregationKeyModels(context.Background(), list, models, []string{"workbuddy:cn"})
	entry := aggregationTestEntry(got, "logical")
	if entry == nil || entry["max_output_tokens"] != 4096 || entry["supports_images"] != true {
		t.Fatalf("CN grant did not resolve the region-wide member independently: %#v", got)
	}
}

func TestAggregationKeyModelsFiltersDocumentMembersByProviderGrant(t *testing.T) {
	list := aggregationCatalogLister{{
		ID: "logical-document", Name: "Logical document", Enabled: true,
		Document: `{"version":1,"steps":[{"id":"m","kind":"member","provider":"qoder","region":"global","model":"member-a"}]}`,
	}}
	allowed := AggregationKeyModels(context.Background(), list, nil, []string{"qoder:global"})
	if len(allowed) != 1 || allowed[0]["id"] != "logical-document" {
		t.Fatalf("document member grant view = %#v, want logical-document", allowed)
	}
	denied := AggregationKeyModels(context.Background(), list, nil, []string{"trae:cn"})
	if len(denied) != 0 {
		t.Fatalf("out-of-scope document member leaked: %#v", denied)
	}
}

func TestMergeAggregationModelsUsesDocumentInsteadOfStaleMembers(t *testing.T) {
	models := []map[string]any{
		{
			"id": "document-member", "provider": "qoder",
			"catalog_context_length": 200000, "max_output_tokens": 64000,
		},
		{
			"id": "stale-member", "provider": "workbuddy",
			"catalog_context_length": 128000, "max_output_tokens": 32000,
		},
	}
	list := aggregationCatalogLister{
		{
			ID: "nested", Name: "Nested", Enabled: true,
			Document: `{"version":1,"steps":[{"id":"m","kind":"member","provider":"qoder","model":"document-member"}]}`,
		},
		{
			ID: "logical-document", Name: "Logical document", Enabled: true,
			Document: `{"version":1,"steps":[{"id":"g","kind":"group","aggregation_id":"nested"}]}`,
			Members:  []accounts.AggregationMember{{Provider: "workbuddy", Model: "stale-member"}},
		},
	}

	got := MergeAggregationModels(context.Background(), list, models)
	entry := aggregationTestEntry(got, "logical-document")
	if entry == nil {
		t.Fatalf("document-backed aggregation missing: %#v", got)
	}
	if aggregationTestEntry(got, "document-member") != nil {
		t.Fatalf("document member was not hidden: %#v", got)
	}
	if aggregationTestEntry(got, "stale-member") == nil {
		t.Fatalf("stale snapshot member was hidden: %#v", got)
	}
	if entry["aggregation_members"] != 1 || entry["catalog_context_length"] != 200000 {
		t.Fatalf("aggregation metadata came from stale members: %#v", entry)
	}
}

func TestMergeAggregationModelsIncludesDocumentOnlyAggregation(t *testing.T) {
	models := []map[string]any{{
		"id": "document-member", "provider": "qoder", "catalog_context_length": 200000,
	}}
	list := aggregationCatalogLister{{
		ID: "logical-document", Name: "Logical document", Enabled: true,
		Document: `{"version":1,"steps":[{"id":"m","kind":"member","provider":"qoder","model":"document-member"}]}`,
	}}

	got := MergeAggregationModels(context.Background(), list, models)
	entry := aggregationTestEntry(got, "logical-document")
	if entry == nil || entry["aggregation_members"] != 1 {
		t.Fatalf("document-only aggregation missing or miscounted: %#v", got)
	}
	if aggregationTestEntry(got, "document-member") != nil {
		t.Fatalf("document member was not hidden: %#v", got)
	}
}

func TestAggregationKeyModelsUsesDocumentMembersForGrantsAndCapabilities(t *testing.T) {
	models := []map[string]any{
		{
			"id": "document-member", "provider": "qoder", "regions": []string{"global"},
			"catalog_context_length": 200000,
		},
		{
			"id": "stale-member", "provider": "workbuddy", "regions": []string{"cn"},
			"catalog_context_length": 128000,
		},
	}
	list := aggregationCatalogLister{
		{
			ID: "nested", Name: "Nested", Enabled: true,
			Document: `{"version":1,"steps":[{"id":"m","kind":"member","provider":"qoder","region":"global","model":"document-member"}]}`,
		},
		{
			ID: "logical-document", Name: "Logical document", Enabled: true,
			Document: `{"version":1,"steps":[{"id":"g","kind":"group","aggregation_id":"nested"}]}`,
			Members:  []accounts.AggregationMember{{Provider: "workbuddy", Region: "cn", Model: "stale-member"}},
		},
	}

	got := AggregationKeyModels(context.Background(), list, models, []string{"qoder:global"})
	entry := aggregationTestEntry(got, "logical-document")
	if entry == nil {
		t.Fatalf("document member grant was not honored: %#v", got)
	}
	if entry["aggregation_members"] != 1 || entry["catalog_context_length"] != 200000 {
		t.Fatalf("aggregation metadata came from stale members: %#v", entry)
	}
}

func TestAggregationCatalogDoesNotFallBackFromInvalidDocument(t *testing.T) {
	models := []map[string]any{{"id": "member-a", "provider": "qoder"}}
	list := aggregationCatalogLister{{
		ID: "logical", Name: "Logical", Enabled: true,
		Document: "{invalid",
		Members:  []accounts.AggregationMember{{Provider: "qoder", Model: "member-a"}},
	}}

	merged := MergeAggregationModels(context.Background(), list, models)
	if len(merged) != 1 || merged[0]["id"] != "member-a" {
		t.Fatalf("invalid document fell back to persisted members: %#v", merged)
	}
	keyModels := AggregationKeyModels(context.Background(), list, models, nil)
	if len(keyModels) != 0 {
		t.Fatalf("invalid document was exposed as a logical model: %#v", keyModels)
	}
}

func TestAggregationKeyModelsAppliesProviderGrantsWithoutCatalog(t *testing.T) {
	list := aggregationCatalogLister{
		{
			ID: "logical-qoder", Name: "Logical Qoder", Enabled: true,
			Members: []accounts.AggregationMember{{Provider: "qoder", Region: "global", Model: "member-a"}},
		},
		{
			ID: "logical-trae", Name: "Logical Trae", Enabled: true,
			Members: []accounts.AggregationMember{{Provider: "trae", Region: "cn", Model: "member-b"}},
		},
	}

	restricted := AggregationKeyModels(context.Background(), list, nil, []string{"qoder:global"})
	if len(restricted) != 1 || restricted[0]["id"] != "logical-qoder" {
		t.Fatalf("provider grant view = %#v, want only logical-qoder", restricted)
	}
	aggregationOnly := AggregationKeyModels(context.Background(), list, nil, []string{accounts.AggregationProvider})
	if len(aggregationOnly) != 2 {
		t.Fatalf("aggregation-only view = %#v, want both logical models", aggregationOnly)
	}
}

func aggregationTestEntry(models []map[string]any, id string) map[string]any {
	for _, model := range models {
		if model["id"] == id {
			return model
		}
	}
	return nil
}

func TestMergeAggregationModelsResolvesMemberByProvider(t *testing.T) {
	models := []map[string]any{
		{"id": "glm-5.2", "provider": "qoder", "catalog_context_length": 200000, "max_output_tokens": 64000},
		{"id": "glm-5.2", "provider": "workbuddy", "regions": []string{"cn"}, "catalog_context_length": 128000, "max_output_tokens": 32000},
	}
	list := aggregationCatalogLister{{
		ID: "pool", Name: "Pool", Enabled: true,
		Members: []accounts.AggregationMember{{Provider: "workbuddy", Region: "cn", Model: "glm-5.2"}},
	}}
	got := MergeAggregationModels(context.Background(), list, models)
	if len(got) != 1 {
		t.Fatalf("both provider rows should be hidden, got %#v", got)
	}
	entry := got[0]
	if entry["catalog_context_length"] != 128000 || entry["max_output_tokens"] != 32000 {
		t.Fatalf("member pinned to workbuddy picked another provider's capabilities: %#v", entry)
	}
	if entry["context_length"] != 128000 || entry["default_context_length"] != 128000 {
		t.Fatalf("display window = %v/%v", entry["context_length"], entry["default_context_length"])
	}
}

func TestMergeAggregationModelsUsesAllRegionCandidates(t *testing.T) {
	models := []map[string]any{
		{"id": "glm", "provider": "qoder", "regions": []string{"cn"}, "catalog_context_length": 128000, "max_output_tokens": 32000, "supports_images": true},
		{"id": "glm", "provider": "qoder", "regions": []string{"global"}, "catalog_context_length": 200000, "max_output_tokens": 64000, "supports_images": false},
	}
	list := aggregationCatalogLister{{
		ID: "pool", Name: "Pool", Enabled: true,
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "glm"}},
	}}
	got := MergeAggregationModels(context.Background(), list, models)
	if len(got) != 1 || got[0]["id"] != "pool" {
		t.Fatalf("both regional rows should be hidden behind one logical ID, got %#v", got)
	}
	entry := got[0]
	if entry["catalog_context_length"] != 128000 || entry["max_output_tokens"] != 32000 {
		t.Fatalf("capabilities ignored one region: %#v", entry)
	}
	if entry["supports_images"] != false {
		t.Fatalf("supports_images must be the intersection of both regions: %#v", entry)
	}
}

func TestMergeAggregationModelsStaysConservativeAcrossMembers(t *testing.T) {
	models := []map[string]any{
		{
			"id": "model-a", "provider": "qoder",
			"catalog_context_length": 200000, "max_output_tokens": 64000, "prompt_max_tokens": 160000,
			"catalog_context_length_max": 1000000, "max_output_tokens_max": 128000, "prompt_max_tokens_max": 936000,
			"reasoning_options": []string{"none", "low", "medium", "high", "max"},
			"reasoning_default": "medium", "supports_images": true, "can_disable_thinking": true,
		},
		{
			"id": "model-b", "provider": "workbuddy",
			"catalog_context_length": 128000, "max_output_tokens": 32000, "prompt_max_tokens": 100000,
			"catalog_context_length_max": 512000, "max_output_tokens_max": 48000, "prompt_max_tokens_max": 450000,
			"reasoning_options": []string{"high", "max"},
			"reasoning_default": "high", "supports_images": false,
		},
	}
	list := aggregationCatalogLister{{
		ID: "pool", Name: "Pool", Enabled: true,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Model: "model-a"},
			{Provider: "workbuddy", Model: "model-b"},
		},
	}}
	got := MergeAggregationModels(context.Background(), list, models)
	entry := aggregationTestEntry(got, "pool")
	if entry == nil {
		t.Fatalf("missing logical entry: %#v", got)
	}
	if entry["catalog_context_length"] != 512000 || entry["max_output_tokens"] != 48000 || entry["prompt_max_tokens"] != 450000 {
		t.Fatalf("numeric intersection = %#v", entry)
	}
	options, _ := entry["reasoning_options"].([]string)
	if len(options) != 2 || options[0] != "high" || options[1] != "max" {
		t.Fatalf("reasoning options = %#v", entry["reasoning_options"])
	}
	if entry["reasoning_default"] != nil || entry["reasoning_effort"] != nil {
		t.Fatalf("members disagree on default, got %#v", entry["reasoning_default"])
	}
	if entry["supports_images"] != false || entry["can_disable_thinking"] != nil {
		t.Fatalf("boolean intersection = %#v", entry)
	}
	if entry["supports_max_mode"] != nil || entry["max_mode"] != nil {
		t.Fatalf("aggregation must not advertise a max tier: %#v", entry["supports_max_mode"])
	}
}

func TestMergeAggregationModelsAppliesConfiguredOverrides(t *testing.T) {
	models := []map[string]any{{
		"id": "model-a", "provider": "qoder",
		"catalog_context_length": 200000, "max_output_tokens": 64000,
		"reasoning_options": []string{"none", "low", "medium", "high", "max"},
		"reasoning_default": "medium",
	}}
	list := aggregationCatalogLister{{
		ID: "pool", Name: "Pool", Enabled: true,
		ContextLength: 1_000_000, MaxOutputTokens: 32000,
		ReasoningOptions: []string{"low", "high", "max"}, ReasoningEffort: "high",
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "model-a"}},
	}}
	got := MergeAggregationModels(context.Background(), list, models)
	entry := aggregationTestEntry(got, "pool")
	if entry == nil {
		t.Fatalf("missing logical entry: %#v", got)
	}
	if entry["catalog_context_length"] != 200000 || entry["context_length"] != 200000 || entry["default_context_length"] != 200000 {
		t.Fatalf("context override = %#v", entry)
	}
	if entry["max_output_tokens"] != 32000 || entry["context_custom"] != false {
		t.Fatalf("max output override = %#v", entry)
	}
	options, _ := entry["reasoning_options"].([]string)
	if len(options) != 3 || options[0] != "low" || options[1] != "high" || options[2] != "max" {
		t.Fatalf("reasoning override = %#v", entry["reasoning_options"])
	}
	if entry["reasoning_default"] != "high" || entry["reasoning_effort"] != "high" {
		t.Fatalf("default effort = %#v", entry["reasoning_default"])
	}
}

func TestMergeAggregationModelsConstrainsConfiguredReasoningToMembers(t *testing.T) {
	models := []map[string]any{
		{
			"id": "model-a", "provider": "qoder",
			"reasoning_options": []string{"low", "high"}, "reasoning_default": "low",
		},
		{
			"id": "model-b", "provider": "workbuddy",
			"reasoning_options": []string{"high", "max"}, "reasoning_default": "high",
		},
	}
	list := aggregationCatalogLister{{
		ID: "pool", Name: "Pool", Enabled: true,
		ReasoningOptions: []string{"low", "high", "max"}, ReasoningEffort: "low",
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Model: "model-a"},
			{Provider: "workbuddy", Model: "model-b"},
		},
	}}

	entry := aggregationTestEntry(MergeAggregationModels(context.Background(), list, models), "pool")
	if entry == nil {
		t.Fatal("missing aggregation entry")
	}
	options, _ := entry["reasoning_options"].([]string)
	if len(options) != 1 || options[0] != "high" {
		t.Fatalf("reasoning options must stay within member intersection: %#v", entry["reasoning_options"])
	}
	if _, ok := entry["reasoning_default"]; ok {
		t.Fatalf("unsupported configured default was advertised: %#v", entry["reasoning_default"])
	}
}

func TestMergeAggregationModelsDropsInheritedDecoration(t *testing.T) {
	models := []map[string]any{{
		"id": "model-a", "provider": "qoder", "native_model": "native-a", "alias_of": "target",
		"catalog_context_length": 200000,
		"context_length":         1_000_000, "default_context_length": 1_000_000,
		"reasoning_effort": "max", "max_mode": true, "context_custom": true,
		"settings_key": "k1", "region": "global", "regions": []string{"global"},
		"credits": "x", "free": true, "supports_max_mode": true,
	}}
	list := aggregationCatalogLister{{
		ID: "pool", Name: "Pool", Enabled: true,
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "model-a"}},
	}}
	got := MergeAggregationModels(context.Background(), list, models)
	entry := aggregationTestEntry(got, "pool")
	if entry == nil {
		t.Fatalf("missing logical entry: %#v", got)
	}
	for _, field := range []string{"native_model", "alias_of", "region", "regions", "credits", "free", "supports_max_mode", "max_mode", "settings_key", "reasoning_effort"} {
		if entry[field] != nil {
			t.Fatalf("%s leaked into the aggregation entry: %#v", field, entry[field])
		}
	}
	if entry["context_length"] != 200000 || entry["default_context_length"] != 200000 {
		t.Fatalf("decorated window leaked: %#v", entry)
	}
	if entry["context_editable"] != false {
		t.Fatalf("context_editable = %v", entry["context_editable"])
	}
}
