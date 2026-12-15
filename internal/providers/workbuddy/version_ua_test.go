package workbuddy

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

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

func TestCatalogDegraded(t *testing.T) {
	models := func(ids ...string) []providers.ModelInfo {
		out := make([]providers.ModelInfo, 0, len(ids))
		for _, id := range ids {
			out = append(out, providers.ModelInfo{NativeModel: id})
		}
		return out
	}
	cases := []struct {
		name      string
		candidate []providers.ModelInfo
		fallback  []providers.ModelInfo
		want      bool
	}{
		{"identical", models("a", "b", "c", "d"), models("a", "b", "c", "d"), false},
		{"adds one", models("a", "b", "c", "d", "e"), models("a", "b", "c", "d"), false},
		{"drops one of four", models("a", "b", "c"), models("a", "b", "c", "d"), true},
		{"drops one of ten", models("a", "b", "c", "d", "e", "f", "g", "h", "i"), models("a", "b", "c", "d", "e", "f", "g", "h", "i", "j"), false},
		{"same size, loses ids", models("a", "b", "x", "y"), models("a", "b", "c", "d"), true},
		{"empty baseline", models("a"), nil, false},
	}
	for _, tc := range cases {
		if got := catalogDegraded(tc.candidate, tc.fallback); got != tc.want {
			t.Errorf("%s: catalogDegraded=%v want %v", tc.name, got, tc.want)
		}
	}
}
