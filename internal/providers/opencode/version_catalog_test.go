package opencode

import "testing"

func TestUserAgentForVersion(t *testing.T) {
	if got := userAgentForVersion("1.20.0"); got != "opencode/1.20.0" {
		t.Fatalf("UA = %q", got)
	}
	if got := userAgentForVersion("opencode/1.20.0"); got != "opencode/1.20.0" {
		t.Fatalf("prefixed UA = %q", got)
	}
	if got := userAgentForVersion(""); got != UserAgent {
		t.Fatalf("empty UA = %q, want %q", got, UserAgent)
	}
}

func TestCatalogUserAgentLegacyEnvPins(t *testing.T) {
	t.Setenv(UserAgentVersionEnv, "9.9.9")
	version, ua, explicit := catalogUserAgent()
	if version != "" || !explicit {
		t.Fatalf("legacy pin version=%q explicit=%v", version, explicit)
	}
	if ua != "opencode/9.9.9" {
		t.Fatalf("UA = %q", ua)
	}
}
