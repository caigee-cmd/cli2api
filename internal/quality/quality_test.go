package quality

import (
	"testing"
	"time"
)

func TestTimelineDerivedDurations(t *testing.T) {
	started := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	tl := Timeline{
		StartedAt:    started,
		HeadAt:       started.Add(120 * time.Millisecond),
		FirstTokenAt: started.Add(350 * time.Millisecond),
		FinishedAt:   started.Add(2 * time.Second),
	}

	if d, ok := tl.HeadWait(); !ok || d != 120*time.Millisecond {
		t.Errorf("HeadWait = %v, %v", d, ok)
	}
	if d, ok := tl.TTFT(); !ok || d != 350*time.Millisecond {
		t.Errorf("TTFT = %v, %v", d, ok)
	}
	if d, ok := tl.Latency(); !ok || d != 2*time.Second {
		t.Errorf("Latency = %v, %v", d, ok)
	}

	var zero Timeline
	if _, ok := zero.TTFT(); ok {
		t.Error("zero timeline must report unobserved TTFT")
	}
}

func TestThroughputHelpers(t *testing.T) {
	started := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	first := started.Add(400 * time.Millisecond)
	finished := started.Add(2 * time.Second)

	if got := FullTPS(100, 2*time.Second); got != 50 {
		t.Errorf("FullTPS = %v, want 50", got)
	}
	if got := DecodeTPS(101, first, finished); got <= 0 {
		t.Errorf("DecodeTPS = %v, want positive", got)
	}
	if got := TPOT(101, first, finished); got <= 0 {
		t.Errorf("TPOT = %v, want positive", got)
	}
	// Fewer than two output tokens carry no decode window.
	if got := DecodeTPS(1, first, finished); got != 0 {
		t.Errorf("DecodeTPS single token = %v, want 0", got)
	}
	if got := TPOT(1, first, finished); got != 0 {
		t.Errorf("TPOT single token = %v, want 0", got)
	}
}

func TestCompletenessClassification(t *testing.T) {
	cases := []struct {
		name string
		in   TerminalFacts
		want Verdict
	}{
		{"client disconnect is not loss", TerminalFacts{CancellationSource: "client_disconnect"}, VerdictClientCanceled},
		{"downstream flush error is delivery lost", TerminalFacts{DownstreamTerminal: "error", FlushState: "error"}, VerdictDeliveryLost},
		{"upstream error truncates", TerminalFacts{UpstreamTerminal: "error"}, VerdictTruncated},
		{"saw done completes", TerminalFacts{SawDone: true}, VerdictComplete},
		{"downstream done completes", TerminalFacts{DownstreamTerminal: "done"}, VerdictComplete},
		{"upstream done completes", TerminalFacts{UpstreamTerminal: "done"}, VerdictComplete},
		{"bare eof is upstream eof", TerminalFacts{UpstreamTerminal: "eof"}, VerdictUpstreamEOF},
		{"nothing observed unknown", TerminalFacts{}, VerdictUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyCompleteness(tc.in); got != tc.want {
				t.Errorf("ClassifyCompleteness = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLostVerdicts(t *testing.T) {
	lost := []Verdict{VerdictTruncated, VerdictUpstreamEOF, VerdictDeliveryLost}
	for _, v := range lost {
		if !v.Lost() {
			t.Errorf("%v should count as lost", v)
		}
	}
	notLost := []Verdict{VerdictComplete, VerdictClientCanceled, VerdictUnknown}
	for _, v := range notLost {
		if v.Lost() {
			t.Errorf("%v should not count as lost", v)
		}
	}
}

func TestSampleRatesAndPercentiles(t *testing.T) {
	s := NewSample(8)
	outcomes := []Outcome{
		{LatencyMs: 100, TTFTMs: 80, TPS: 10, OK: true},
		{LatencyMs: 200, TTFTMs: 90, TPS: 12, OK: true},
		{LatencyMs: 300, TTFTMs: 100, TPS: 8, Errored: true},
		{LatencyMs: 400, TTFTMs: 110, TPS: 6, Lost: true},
	}
	for _, o := range outcomes {
		s.Observe(o)
	}
	snap := s.Snapshot()
	if snap.Requests != 4 {
		t.Errorf("Requests = %d, want 4", snap.Requests)
	}
	if snap.OK != 2 {
		t.Errorf("OK = %d, want 2", snap.OK)
	}
	if snap.Errored != 1 {
		t.Errorf("Errored = %d, want 1", snap.Errored)
	}
	if snap.Lost != 1 {
		t.Errorf("Lost = %d, want 1", snap.Lost)
	}
	if snap.SuccessRate != 0.5 {
		t.Errorf("SuccessRate = %v, want 0.5", snap.SuccessRate)
	}
	if snap.ErrorRate != 0.25 {
		t.Errorf("ErrorRate = %v, want 0.25", snap.ErrorRate)
	}
	if snap.LossRate != 0.25 {
		t.Errorf("LossRate = %v, want 0.25", snap.LossRate)
	}
	if snap.LatencyP50 == nil || *snap.LatencyP50 != 300 {
		t.Errorf("LatencyP50 = %v, want 300", snap.LatencyP50)
	}
	if snap.TTFTP95 == nil || *snap.TTFTP95 != 110 {
		t.Errorf("TTFTP95 = %v, want 110", snap.TTFTP95)
	}
	if snap.AvgTPS != 9 {
		t.Errorf("AvgTPS = %v, want 9", snap.AvgTPS)
	}
}

func TestSampleRingOverwrite(t *testing.T) {
	s := NewSample(3)
	for i := 0; i < 5; i++ {
		s.Observe(Outcome{LatencyMs: i + 1})
	}
	snap := s.Snapshot()
	if snap.Requests != 3 {
		t.Errorf("Requests = %d, want ring capacity 3", snap.Requests)
	}
}

func TestGateInsufficientSampleStaysHealthy(t *testing.T) {
	th := DefaultThresholds()
	report := Evaluate(Snapshot{Requests: 3}, th)
	if report.State != StateHealthy {
		t.Errorf("State = %v, want healthy", report.State)
	}
}

func TestGateTripsOnLoss(t *testing.T) {
	th := DefaultThresholds()
	snap := Snapshot{Requests: 30, Lost: 6, LossRate: 0.2, OK: 24}
	report := Evaluate(snap, th)
	if report.State != StateTripped {
		t.Errorf("State = %v, want tripped", report.State)
	}
}

func TestGateTripsOnError(t *testing.T) {
	th := DefaultThresholds()
	snap := Snapshot{Requests: 30, Errored: 9, ErrorRate: 0.3, OK: 21}
	report := Evaluate(snap, th)
	if report.State != StateTripped {
		t.Errorf("State = %v, want tripped", report.State)
	}
}

func TestGateDegradedOnSlowTTFT(t *testing.T) {
	th := DefaultThresholds()
	ttft := 9_000
	snap := Snapshot{Requests: 30, OK: 30, TTFTP95: &ttft, AvgTPS: 10}
	report := Evaluate(snap, th)
	if report.State != StateDegraded {
		t.Errorf("State = %v, want degraded", report.State)
	}
}

func TestGateHealthyWithinBudget(t *testing.T) {
	th := DefaultThresholds()
	snap := Snapshot{Requests: 30, OK: 30, AvgTPS: 10}
	ttft := 500
	snap.TTFTP95 = &ttft
	report := Evaluate(snap, th)
	if report.State != StateHealthy {
		t.Errorf("State = %v, reasons %v", report.State, report.Reasons)
	}
}
