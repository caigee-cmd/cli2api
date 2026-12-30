package store

import (
	"testing"
	"time"
)

func TestStatsSeriesPlanIndexForCreatedAt(t *testing.T) {
	utc := func(value string) time.Time {
		t.Helper()
		parsed, err := time.Parse(time.RFC3339, value)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}

	tests := []struct {
		name    string
		from    time.Time
		to      time.Time
		created string
		want    int
	}{
		{
			name: "hour bucket",
			from: utc("2026-01-01T10:00:00Z"), to: utc("2026-01-01T13:00:00Z"),
			created: "2026-01-01T11:59:59.123456Z", want: 1,
		},
		{
			name: "quarter-hour bucket",
			from: utc("2026-01-01T10:00:00Z"), to: utc("2026-01-01T11:00:00Z"),
			created: "2026-01-01T10:44:59.123456Z", want: 2,
		},
		{
			name: "daily bucket",
			from: utc("2026-01-01T00:00:00Z"), to: utc("2026-01-04T00:00:00Z"),
			created: "2026-01-03T23:59:59.123456Z", want: 2,
		},
		{
			name: "non-UTC fallback",
			from: utc("2026-01-01T22:00:00Z"), to: utc("2026-01-02T00:00:00Z"),
			created: "2026-01-02T00:20:00+02:00", want: 1,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			plan := newStatsSeriesPlan(test.from, test.to)
			got, ok := plan.indexForCreatedAt(test.created)
			if !ok || got != test.want {
				t.Fatalf("indexForCreatedAt(%q) = %d, %v, want %d", test.created, got, ok, test.want)
			}
		})
	}
}
