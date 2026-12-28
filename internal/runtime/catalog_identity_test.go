package runtime

import "testing"

func TestCatalogIdentityChannels(t *testing.T) {
	ch, _ := catalogIdentity("workbuddy", "cn")
	if ch != "workbuddy-cn" {
		t.Fatalf("cn channel=%q", ch)
	}
	ch, _ = catalogIdentity("workbuddy", "global")
	if ch != "workbuddy-global" {
		t.Fatalf("global channel=%q", ch)
	}
	ch, _ = catalogIdentity("kimi", "")
	if ch != "kimi" {
		t.Fatalf("kimi channel=%q", ch)
	}
	ch, _ = catalogIdentity("opencode", "global")
	if ch != "opencode" {
		t.Fatalf("opencode channel=%q", ch)
	}
	ch, _ = catalogIdentity("trae", "cn")
	if ch != "trae" {
		t.Fatalf("trae channel=%q", ch)
	}
	ch, _ = catalogIdentity("qwenwork", "cn")
	if ch != "qwenwork-cn" {
		t.Fatalf("qwenwork channel=%q", ch)
	}
	ch, _ = catalogIdentity("qoder", "cn")
	if ch != "" {
		t.Fatalf("qoder has no catalog version channel, got %q", ch)
	}
}

func TestCatalogIdentityStaleEmptyChannel(t *testing.T) {
	if catalogIdentityStale("", "1.0.0") {
		t.Fatal("empty channel must not be stale")
	}
	if catalogIdentityStale("missing-channel", "1.0.0") {
		// Get on unknown channel returns ""
		t.Fatal("unknown channel must not be stale")
	}
}

func TestCatalogIdentityStaleWhenLiveVersionAppearedAfterStamp(t *testing.T) {
	t.Setenv("CLI2API_KIMI_VERSION", "2.0.0")
	if !catalogIdentityStale("kimi", "") {
		t.Fatal("a catalog stamped before the first live version must be stale")
	}
}
