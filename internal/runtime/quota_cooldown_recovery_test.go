package runtime

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestQuotaInfoShowsCapacity(t *testing.T) {
	available := true
	unavailable := false
	cases := []struct {
		name string
		info *providers.QuotaInfo
		want bool
	}{
		{name: "nil", info: nil, want: false},
		{name: "exceeded flag wins", info: &providers.QuotaInfo{Exceeded: true, Remaining: 10}, want: false},
		{name: "silent provider", info: &providers.QuotaInfo{}, want: false},
		{
			name: "percentage alone is not capacity",
			info: &providers.QuotaInfo{Percentage: 42},
			want: false,
		},
		{
			name: "numeric remaining",
			info: &providers.QuotaInfo{Remaining: 1200, Total: 5000},
			want: true,
		},
		{
			name: "windows all have room",
			info: &providers.QuotaInfo{Windows: []providers.QuotaWindow{{Remaining: 10}, {Remaining: 5}}},
			want: true,
		},
		{
			name: "one exhausted window keeps the park",
			info: &providers.QuotaInfo{Windows: []providers.QuotaWindow{{Remaining: 10}, {Exceeded: true}}},
			want: false,
		},
		{
			name: "package with room",
			info: &providers.QuotaInfo{Packages: []providers.QuotaPackage{{Remain: 3}}},
			want: true,
		},
		{
			name: "packages empty",
			info: &providers.QuotaInfo{Packages: []providers.QuotaPackage{{Remain: 0}, {Remain: 0}}},
			want: false,
		},
		{
			name: "add-on bucket available",
			info: &providers.QuotaInfo{AddOnAvailable: &available, AddOnRemaining: 4},
			want: true,
		},
		{
			name: "add-on bucket reported unavailable",
			info: &providers.QuotaInfo{AddOnAvailable: &unavailable, AddOnRemaining: 4},
			want: false,
		},
		{
			name: "resource package available",
			info: &providers.QuotaInfo{ResourcePackageAvailable: &available, ResourcePackageRemaining: 7},
			want: true,
		},
		{
			name: "available flag without remaining",
			info: &providers.QuotaInfo{ResourcePackageAvailable: &available},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := quotaInfoShowsCapacity(tc.info); got != tc.want {
				t.Fatalf("quotaInfoShowsCapacity = %v, want %v", got, tc.want)
			}
		})
	}
}
