package control

import (
	"testing"
)

func dedupeEntry(id, provider string, regions []string, extra map[string]any) map[string]any {
	entry := map[string]any{
		"id":       id,
		"provider": provider,
		"owned_by": provider,
	}
	if len(regions) > 0 {
		entry["regions"] = regions
	}
	for key, value := range extra {
		entry[key] = value
	}
	return entry
}

func TestDedupeModelEntriesMergesLiveAndProvenDuplicates(t *testing.T) {
	live := dedupeEntry("deepseek-v4.1-flash-1017", "workbuddy", []string{"cn"}, map[string]any{
		"display_name": "deepseek-v4.1-flash-1017",
		"native_model": "deepseek-v4.1-flash-1017",
		"credits":      "x0.11",
	})
	proven := dedupeEntry("deepseek-v4.1-flash-1017", "workbuddy", []string{"cn"}, map[string]any{
		"proven": true,
	})

	got := DedupeModelEntries([]map[string]any{live, proven}, false)
	if len(got) != 1 {
		t.Fatalf("expected one row, got %d", len(got))
	}
	row := got[0]
	if _, exists := row["proven"]; exists {
		t.Fatalf("live row must win and not carry proven marker: %#v", row)
	}
	if row["credits"] != "x0.11" {
		t.Fatalf("credits lost: %#v", row["credits"])
	}
	if row["native_model"] != "deepseek-v4.1-flash-1017" {
		t.Fatalf("native_model lost: %#v", row["native_model"])
	}
	if regions := EntryModelRegions(row); len(regions) != 1 || regions[0] != "cn" {
		t.Fatalf("regions = %v, want [cn]", regions)
	}
}

func TestDedupeModelEntriesUpgradesProvenRepresentative(t *testing.T) {
	proven := dedupeEntry("m", "wb", []string{"cn"}, map[string]any{"proven": true})
	live := dedupeEntry("m", "wb", []string{"cn"}, map[string]any{"native_model": "native-m"})

	got := DedupeModelEntries([]map[string]any{proven, live}, false)
	if len(got) != 1 {
		t.Fatalf("expected one row, got %d", len(got))
	}
	if got[0]["native_model"] != "native-m" {
		t.Fatalf("real row fields must fold into surviving position: %#v", got[0])
	}
	if _, exists := got[0]["proven"]; exists {
		t.Fatalf("proven marker must be cleared after real merge: %#v", got[0])
	}
}

func TestDedupeModelEntriesUnionsRegionsInMergeMode(t *testing.T) {
	cn := dedupeEntry("m", "wb", []string{"cn"}, map[string]any{"credits": "x1"})
	global := dedupeEntry("m", "wb", []string{"global"}, map[string]any{"credits": "x1"})

	got := DedupeModelEntries([]map[string]any{cn, global}, false)
	if len(got) != 1 {
		t.Fatalf("merge mode should collapse regions, got %d rows", len(got))
	}
	regions := EntryModelRegions(got[0])
	if len(regions) != 2 {
		t.Fatalf("regions = %v, want cn+global", regions)
	}
	if _, exists := got[0]["region"]; exists {
		t.Fatalf("stale singular region must be removed: %#v", got[0])
	}
}

func TestDedupeModelEntriesKeepsRegionsSeparateInExpandMode(t *testing.T) {
	cn := dedupeEntry("m", "wb", []string{"cn"}, nil)
	global := dedupeEntry("m", "wb", []string{"global"}, nil)

	got := DedupeModelEntries([]map[string]any{cn, global}, true)
	if len(got) != 2 {
		t.Fatalf("expand mode must keep one row per region, got %d", len(got))
	}
}

func TestDedupeModelEntriesKeepsProvidersAndPriceConflicts(t *testing.T) {
	a := dedupeEntry("m", "workbuddy", []string{"cn"}, map[string]any{"credits": "x1"})
	b := dedupeEntry("m", "trae", []string{"cn"}, map[string]any{"credits": "x1"})
	got := DedupeModelEntries([]map[string]any{a, b}, false)
	if len(got) != 2 {
		t.Fatalf("different providers must not merge, got %d", len(got))
	}

	cheap := dedupeEntry("p", "wb", []string{"cn"}, map[string]any{"credits": "x0.11"})
	pricey := dedupeEntry("p", "wb", []string{"cn"}, map[string]any{"credits": "x0.99"})
	priced := DedupeModelEntries([]map[string]any{cheap, pricey}, false)
	if len(priced) != 1 {
		t.Fatalf("same id should collapse to one row, got %d", len(priced))
	}
	if credits, exists := priced[0]["credits"]; exists {
		t.Fatalf("conflicting credits must be dropped, got %v", credits)
	}
}

func TestEnsureProvenModelsMatchesPrefixedProvenID(t *testing.T) {
	live := dedupeEntry("deepseek-v4.1-flash-1017", "workbuddy", []string{"cn"}, nil)
	pool := []AccountModelAllow{{
		Provider:     "workbuddy",
		Region:       "cn",
		ProvenModels: []string{"workbuddy/deepseek-v4.1-flash-1017"},
	}}

	got := EnsureProvenModels([]map[string]any{live}, pool)
	if len(got) != 1 {
		t.Fatalf("prefixed proven id must match the live row, got %d rows: %#v", len(got), got)
	}
	if _, exists := got[0]["proven"]; exists {
		t.Fatalf("matched live row must not be replaced by a proven extra: %#v", got[0])
	}
}

func TestExpandModelAliasesMatchesPrefixedTarget(t *testing.T) {
	live := dedupeEntry("deepseek-v4.1-flash", "workbuddy", []string{"cn"}, nil)
	pool := []AccountModelAllow{{
		Provider: "workbuddy",
		Region:   "cn",
		Aliases: map[string]string{
			"flash-alias": "workbuddy/deepseek-v4.1-flash",
		},
	}}

	got := ExpandModelAliases([]map[string]any{live}, pool)
	if len(got) != 2 {
		t.Fatalf("alias should expand against prefixed target, got %d rows", len(got))
	}
	if got[1]["id"] != "flash-alias" || got[1]["alias_of"] != "deepseek-v4.1-flash" {
		t.Fatalf("unexpected alias entry: %#v", got[1])
	}
}
