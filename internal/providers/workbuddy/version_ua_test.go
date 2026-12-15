package workbuddy

import "testing"

func TestWithCLIVersionOnlyReplacesCLISegment(t *testing.T) {
	ua := "WorkBuddy/5.11.3 WorkBuddy/5.11.3 CLI/2.176.0"
	got := withCLIVersion(ua, "2.191.3")
	want := "WorkBuddy/5.11.3 WorkBuddy/5.11.3 CLI/2.191.3"
	if got != want {
		t.Fatalf("UA = %q, want %q", got, want)
	}

	// Desktop-only UAs without a CLI token must remain untouched.
	desktop := "WorkBuddy/5.11.4 WorkBuddy/5.11.4"
	if got := withCLIVersion(desktop, "2.191.3"); got != desktop {
		t.Fatalf("desktop UA changed: %q", got)
	}
}
