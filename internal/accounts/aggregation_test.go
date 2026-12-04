package accounts

import (
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestSplitProviderModelPrefix(t *testing.T) {
	for _, entry := range providers.List() {
		for _, variant := range []struct{ suffix, region string }{
			{"", ""}, {"-cn", "cn"}, {"-gl", "global"}, {"-auto", ""},
		} {
			model := entry.ID + variant.suffix + "/namespace/upstream"
			if provider, region, bare := SplitProviderModelPrefix(model); provider != entry.ID || region != variant.region || bare != "namespace/upstream" {
				t.Errorf("SplitProviderModelPrefix(%q) = %q, %q, %q", model, provider, region, bare)
			}
		}
	}
	for _, tc := range []struct{ model, provider, region, bare string }{
		{" muse-cn/upstream ", "meta", "cn", "upstream"},
		{"qoder/", "qoder", "", ""},
		{"qoder-cn/ model", "qoder", "cn", " model"},
		{" Qoder-cn/model ", "", "", "Qoder-cn/model"},
		{"qoder /model", "", "", "qoder /model"},
		{"qoder-global/model", "", "", "qoder-global/model"},
		{"team/model", "", "", "team/model"},
		{"qoder", "", "", "qoder"},
		{" ", "", "", ""},
	} {
		if provider, region, bare := SplitProviderModelPrefix(tc.model); provider != tc.provider || region != tc.region || bare != tc.bare {
			t.Errorf("SplitProviderModelPrefix(%q) = %q, %q, %q; want %q, %q, %q", tc.model, provider, region, bare, tc.provider, tc.region, tc.bare)
		}
	}
}

func TestPrepareCreateAggregationReservesOnlyDirectModelPrefixes(t *testing.T) {
	input := CreateAggregation{Members: []AggregationMember{{Provider: "qoder", Model: "upstream"}}}
	for _, id := range []string{" qOdEr/upstream ", "workbuddy-cn/upstream", "muse-gl/upstream", "codex-auto/name"} {
		input.ID = id
		if _, err := PrepareCreateAggregation(input); err == nil || !strings.Contains(err.Error(), "reserved provider prefix") {
			t.Errorf("Create with reserved ID %q returned %v", id, err)
		}
	}
	for _, id := range []string{"qoder", "team/review", "qoder-global/review", "review/qoder", "preview", "team/new"} {
		input.ID = id
		if got, err := PrepareCreateAggregation(input); err != nil || got.ID != id {
			t.Errorf("Create with ID %q returned %q, %v", id, got.ID, err)
		}
	}
}

func TestPrepareCreateAggregationRejectsUnmanageablePaths(t *testing.T) {
	for _, id := range []string{" new ", "/", "/team", "team/", "team//review"} {
		input := CreateAggregation{ID: id, Members: []AggregationMember{{Provider: "qoder", Model: "upstream"}}}
		if _, err := PrepareCreateAggregation(input); err == nil {
			t.Errorf("Create with ID %q succeeded", id)
		}
	}
}

func TestFlatAggregationMemberProviderPrefixKeepsItsRegion(t *testing.T) {
	for _, tc := range []struct {
		provider, region, model string
		wantRegion, wantModel   string
	}{
		{"qoder", "", " QODER-CN/upstream ", "cn", "upstream"},
		{"qoder", "GL", "qoder-global/upstream", "gl", "upstream"},
		{"qoder", "cn", "qoder-auto/upstream", "cn", "upstream"},
		{"meta", "", "muse-gl/upstream", "global", "upstream"},
		{"command", "", "command/org/upstream", "", "org/upstream"},
		{"command", "", "qoder-cn/upstream", "", "qoder-cn/upstream"},
		{"opencode", "go", "opencode-go/upstream", "go", "upstream"},
	} {
		member := AggregationMember{Provider: tc.provider, Region: tc.region, Model: tc.model}
		got, err := PrepareCreateAggregation(CreateAggregation{ID: "logical", Members: []AggregationMember{member}})
		if err != nil || len(got.Members) != 1 || got.Members[0].Region != tc.wantRegion || got.Members[0].Model != tc.wantModel {
			t.Errorf("member %+v normalized to %+v, %v; want model %q and region %q", member, got.Members, err, tc.wantModel, tc.wantRegion)
		}
	}
	conflict := []AggregationMember{{Provider: "qoder", Region: "global", Model: "qoder-cn/upstream"}}
	if _, err := PrepareCreateAggregation(CreateAggregation{ID: "logical", Members: conflict}); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("creation accepted conflicting region: %v", err)
	}
	if _, err := ApplyAggregationUpdate(Aggregation{ID: "logical"}, UpdateAggregation{Members: &conflict}); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("update accepted conflicting region: %v", err)
	}
}
