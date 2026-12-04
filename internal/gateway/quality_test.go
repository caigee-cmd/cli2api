package gateway

import (
	"testing"
	"time"
)

func TestDeriveRelayQuality(t *testing.T) {
	started := time.Now().UTC().Add(-500 * time.Millisecond)
	first := started.Add(200 * time.Millisecond)
	completion := 40
	stats := &StreamRelayStats{
		CompletionTokens:   &completion,
		FirstTokenAt:       &first,
		UpstreamTerminal:   "done",
		DownstreamTerminal: "done",
		FlushState:         "ok",
		SawDone:            true,
	}

	deriveRelayQuality(started, stats)

	if stats.OutputTPS <= 0 {
		t.Error("OutputTPS not computed")
	}
	if stats.DecodeTPS <= 0 {
		t.Error("DecodeTPS not computed")
	}
	if stats.TPOT <= 0 {
		t.Error("TPOT not computed")
	}
	if stats.Completeness != "complete" {
		t.Errorf("Completeness = %q, want complete", stats.Completeness)
	}
	if stats.RelayEndAt.IsZero() {
		t.Error("RelayEndAt not set")
	}
}

func TestDeriveRelayQualityNilStats(t *testing.T) {
	deriveRelayQuality(time.Now().UTC(), nil) // must not panic
}
