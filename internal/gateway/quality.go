package gateway

import (
	"time"

	"github.com/caigee-cmd/cli2api/internal/quality"
)

// deriveRelayQuality fills the derived throughput, TPOT, and delivery-verdict
// facts on the relay stats. It is pure computation: persisted terminal facts
// remain the source the stats aggregation reads, while these transient values
// are available to tests and in-memory diagnostics.
func deriveRelayQuality(started time.Time, stats *StreamRelayStats) {
	if stats == nil {
		return
	}
	finished := time.Now().UTC()
	stats.RelayEndAt = finished
	completion := 0
	if stats.CompletionTokens != nil {
		completion = *stats.CompletionTokens
	}
	stats.OutputTPS = quality.FullTPS(completion, finished.Sub(started))
	if stats.FirstTokenAt != nil {
		stats.DecodeTPS = quality.DecodeTPS(completion, *stats.FirstTokenAt, finished)
		stats.TPOT = quality.TPOT(completion, *stats.FirstTokenAt, finished)
	}
	stats.Completeness = string(quality.ClassifyCompleteness(quality.TerminalFacts{
		UpstreamTerminal:   stats.UpstreamTerminal,
		DownstreamTerminal: stats.DownstreamTerminal,
		FlushState:         stats.FlushState,
		SawDone:            stats.SawDone,
	}))
}
