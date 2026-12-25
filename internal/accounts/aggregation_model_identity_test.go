package accounts

import "testing"

func TestNormalizeAggregationMembersPreservesNativeModelNamespaces(t *testing.T) {
	members, err := NormalizeAggregationMembers([]AggregationMember{
		{Provider: "workbuddy", Region: "cn", Model: "workbuddy-cn/glm-5.3"},
		{Provider: "command", Region: "", Model: "command/deepseek/deepseek-v4-pro"},
		{Provider: "command", Region: "", Model: "moonshotai/deepseek-v4-pro"},
		{Provider: "muse", Region: "gl", Model: "muse-gl/muse-model"},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]AggregationMember{}
	for _, member := range members {
		got[member.Model] = member
	}
	if _, ok := got["glm-5.3"]; !ok {
		t.Fatalf("provider-region prefix was not removed: %+v", members)
	}
	if _, ok := got["deepseek/deepseek-v4-pro"]; !ok {
		t.Fatalf("org-scoped native model was collapsed: %+v", members)
	}
	if _, ok := got["moonshotai/deepseek-v4-pro"]; !ok {
		t.Fatalf("second org-scoped native model was collapsed: %+v", members)
	}
	muse, ok := got["muse-model"]
	if !ok || muse.Provider != "meta" || muse.Region != "global" {
		t.Fatalf("provider/region aliases were not canonicalized: %+v", members)
	}
}

func TestBareAggregationModelRejectsMismatchedRegionPrefix(t *testing.T) {
	got := BareAggregationModel("qoder", "cn", "qoder-gl/glm-5.2")
	if got != "qoder-gl/glm-5.2" {
		t.Fatalf("mismatched region prefix was silently discarded: %q", got)
	}
}
func TestNormalizeAggregationMembersRejectsMissingProvider(t *testing.T) {
	if _, err := NormalizeAggregationMembers([]AggregationMember{{Model: "glm-5.2"}}); err == nil {
		t.Fatal("missing provider must be rejected instead of defaulting to qoder")
	}
}
