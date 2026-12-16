package providers

import (
	"strings"
	"testing"
	"time"
)

func TestCheckinPoliciesUseProviderServerClock(t *testing.T) {
	for _, descriptor := range List() {
		for _, region := range descriptor.Regions {
			if region.Checkin == nil {
				continue
			}
			if region.Checkin.Timezone == "" || region.Checkin.Timezone == "Local" {
				t.Fatalf("%s/%s check-in must use an explicit server timezone, got %q", descriptor.ID, region.ID, region.Checkin.Timezone)
			}
			if _, err := time.LoadLocation(region.Checkin.Timezone); err != nil {
				t.Fatalf("%s/%s invalid server timezone %q: %v", descriptor.ID, region.ID, region.Checkin.Timezone, err)
			}
		}
	}
}

func TestListIncludesEveryRegisteredDescriptor(t *testing.T) {
	listed := List()
	seen := make(map[string]struct{}, len(listed))
	for _, descriptor := range listed {
		if _, duplicate := seen[descriptor.ID]; duplicate {
			t.Fatalf("duplicate provider %q", descriptor.ID)
		}
		seen[descriptor.ID] = struct{}{}
	}
	for id := range registry {
		if _, ok := seen[id]; !ok {
			t.Fatalf("provider %q is registered but missing from List", id)
		}
	}
	codex, ok := Get("codex")
	if !ok {
		t.Fatal("codex descriptor missing")
	}
	if codex.Runtime != RuntimeInProcess || codex.DefaultRegion != "global" || !codex.SupportsAuthType(AuthOAuth) {
		t.Fatalf("unexpected codex descriptor: %+v", codex)
	}
}

func TestOpenCodeDescriptorRegistered(t *testing.T) {
	descriptor, ok := Get("opencode")
	if !ok {
		t.Fatal("opencode descriptor missing")
	}
	if descriptor.Runtime != RuntimeInProcess || descriptor.DefaultRegion != "go" {
		t.Fatalf("unexpected opencode descriptor: %+v", descriptor)
	}
	if !descriptor.SupportsCredentialFormat("opencode-key-v1") || !descriptor.SupportsAuthType(AuthPAT) {
		t.Fatal("opencode must accept a pasted API key")
	}
	if descriptor.Capabilities.BrowserLogin || descriptor.Capabilities.Reasoning || descriptor.Capabilities.Login {
		t.Fatal("opencode must not advertise browser login, reasoning levels, or an OAuth session")
	}
	if _, region, err := Resolve("opencode", ""); err != nil || region.ID != "go" || region.ChatBase != "https://opencode.ai/zen/go/v1" {
		t.Fatalf("resolve opencode default region: %+v, %v", region, err)
	}
	if _, region, err := Resolve("opencode", "zen"); err != nil || region.ID != "zen" || region.ChatBase != "https://opencode.ai/zen/v1" {
		t.Fatalf("resolve opencode zen: %+v, %v", region, err)
	}
	if _, ok := CheckinFor("opencode", "go"); ok {
		t.Fatal("opencode does not advertise check-in")
	}
}

func TestFreeMilkDescriptorRegistered(t *testing.T) {
	descriptor, ok := Get("freemilk")
	if !ok {
		t.Fatal("freemilk descriptor missing")
	}
	if descriptor.Runtime != RuntimeInProcess || descriptor.DefaultRegion != "global" {
		t.Fatalf("unexpected freemilk descriptor: %+v", descriptor)
	}
	if !descriptor.Capabilities.BrowserLogin || !descriptor.Capabilities.Login || !descriptor.Capabilities.Reasoning {
		t.Fatal("freemilk must advertise browser login and reasoning")
	}
	if !descriptor.SupportsCredentialFormat("freemilk-oauth-v1") || !descriptor.SupportsAuthType(AuthOAuth) {
		t.Fatal("freemilk must accept the oauth credential")
	}
	if _, region, err := Resolve("freemilk", ""); err != nil || region.ChatBase != "https://ai.milq.ai" || region.AuthBase != "https://api.milq.ai" {
		t.Fatalf("resolve freemilk: %+v, %v", region, err)
	}
}

func TestDoubaoWorkDescriptorRegistered(t *testing.T) {
	descriptor, ok := Get("doubaowork")
	if !ok {
		t.Fatal("doubaowork descriptor missing")
	}
	if descriptor.Runtime != RuntimeInProcess || descriptor.DefaultRegion != "cn" {
		t.Fatalf("unexpected doubaowork descriptor: %+v", descriptor)
	}
	if !descriptor.SupportsCredentialFormat("doubaowork-cookie-v1") {
		t.Fatal("doubaowork must accept credential format doubaowork-cookie-v1")
	}
	if _, region, err := Resolve("doubaowork", ""); err != nil || region.ID != "cn" {
		t.Fatalf("resolve doubaowork default region: %+v, %v", region, err)
	}
	if err := ValidateCredentialFormat("doubaowork", "doubaowork-cookie-v1"); err != nil {
		t.Fatalf("validate doubaowork credential format: %v", err)
	}
	if err := ValidateCredentialFormat("doubaowork", "zhipu-key-v1"); err == nil {
		t.Fatal("doubaowork must reject a foreign credential format")
	}
	// No alias: the canonical id is the only accepted spelling.
	if _, ok := Get("doubao"); ok {
		t.Fatal("doubao alias must not resolve; only doubaowork is canonical")
	}
}

func TestQwenWorkAdvertisesDailyCheckin(t *testing.T) {
	for _, region := range []string{"global", "cn"} {
		policy, ok := CheckinFor("qwenwork", region)
		if !ok || policy == nil {
			t.Fatalf("region %s: qwenwork check-in not advertised", region)
		}
		if policy.Timezone != "Asia/Shanghai" {
			t.Fatalf("region %s: timezone=%q", region, policy.Timezone)
		}
	}
	descriptor, ok := Get("qwenwork")
	if !ok || !descriptor.SupportsCheckin() {
		t.Fatal("qwenwork descriptor must support check-in")
	}
}

func TestMiniMaxCodeAdvertisesDailyCheckin(t *testing.T) {
	for _, region := range []string{"cn", "global"} {
		policy, ok := CheckinFor("minimaxcode", region)
		if !ok || policy == nil {
			t.Fatalf("region %s: minimaxcode check-in not advertised", region)
		}
		if policy.Timezone != "Asia/Shanghai" {
			t.Fatalf("region %s: timezone=%q", region, policy.Timezone)
		}
	}
	descriptor, ok := Get("minimaxcode")
	if !ok || !descriptor.SupportsCheckin() {
		t.Fatal("minimaxcode descriptor must support check-in")
	}
}

func TestDevecoDescriptorRegistered(t *testing.T) {
	descriptor, ok := Get("deveco")
	if !ok {
		t.Fatal("deveco descriptor missing")
	}
	if descriptor.Runtime != RuntimeInProcess || descriptor.DefaultRegion != "cn" {
		t.Fatalf("unexpected deveco descriptor: %+v", descriptor)
	}
	if descriptor.Label != "DevEco Code" {
		t.Fatalf("deveco label = %q", descriptor.Label)
	}
	if !descriptor.SupportsAuthType(AuthOAuth) || !descriptor.SupportsCredentialFormat("deveco-oauth-v1") {
		t.Fatal("deveco must accept the oauth credential")
	}
	if !descriptor.Capabilities.Chat || !descriptor.Capabilities.Stream || !descriptor.Capabilities.Tools ||
		!descriptor.Capabilities.Images || !descriptor.Capabilities.Reasoning || !descriptor.Capabilities.ModelCatalog ||
		!descriptor.Capabilities.Login || !descriptor.Capabilities.BrowserLogin || !descriptor.Capabilities.ImportExport {
		t.Fatal("deveco must advertise chat/stream/tools/images/reasoning/catalog/login/import")
	}
	if descriptor.Capabilities.Usage || descriptor.Capabilities.PATLogin {
		t.Fatal("deveco must not advertise usage or PAT login")
	}
	if descriptor.SupportsCheckin() {
		t.Fatal("deveco must not advertise check-in")
	}
	if _, region, err := Resolve("deveco", ""); err != nil || region.ID != "cn" || region.ChatBase != "https://cn.devecostudio.huawei.com" {
		t.Fatalf("resolve deveco default region: %+v, %v", region, err)
	}
	if err := ValidateCredentialFormat("deveco", "deveco-oauth-v1"); err != nil {
		t.Fatalf("validate deveco credential format: %v", err)
	}
	if err := ValidateCredentialFormat("deveco", "zhipu-key-v1"); err == nil {
		t.Fatal("deveco must reject a foreign credential format")
	}
	found := false
	for _, prefix := range RoutePrefixes() {
		if prefix == "deveco/" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("deveco route prefix missing")
	}
}

func TestRoutePrefixesCoverEveryRegisteredFamily(t *testing.T) {
	prefixes := RoutePrefixes()
	got := map[string]struct{}{}
	for i, prefix := range prefixes {
		if !strings.HasSuffix(prefix, "/") || strings.Contains(strings.TrimSuffix(prefix, "/"), "/") {
			t.Fatalf("bad route prefix %q", prefix)
		}
		if _, dup := got[prefix]; dup {
			t.Fatalf("duplicate route prefix %q", prefix)
		}
		got[prefix] = struct{}{}
		for _, earlier := range prefixes[:i] {
			if strings.HasPrefix(prefix, earlier) || strings.HasPrefix(earlier, prefix) {
				t.Fatalf("route prefix %q shadows %q", prefix, earlier)
			}
		}
	}
	for _, descriptor := range List() {
		if _, ok := got[descriptor.ID+"/"]; !ok {
			t.Fatalf("registered provider %q has no route prefix", descriptor.ID)
		}
	}
	if _, ok := got["muse/"]; !ok {
		t.Fatal("muse alias prefix missing")
	}
	if _, ok := got["custom/"]; !ok {
		t.Fatal("custom route prefix missing")
	}
}
