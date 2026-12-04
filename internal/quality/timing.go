package quality

import "time"

// Timeline captures the gateway-observed wall-clock events for one request.
// A zero time means the event was not observed; every derived report returns
// ok=false rather than a misleading zero duration.
type Timeline struct {
	// StartedAt is when the gateway accepted the public request.
	StartedAt time.Time
	// HeadAt is when the upstream response head (headers + first byte) arrived.
	HeadAt time.Time
	// FirstTokenAt is when the first non-empty content token was relayed.
	FirstTokenAt time.Time
	// FinishedAt is when the terminal frame was flushed / the stream closed.
	FinishedAt time.Time
}

// HeadWait is the queue + connect + prefill wait up to the upstream head. It
// is separate from TTFT: a proxy may return 200 and then black-hole the body.
func (t Timeline) HeadWait() (time.Duration, bool) {
	if t.StartedAt.IsZero() || t.HeadAt.IsZero() {
		return 0, false
	}
	return t.HeadAt.Sub(t.StartedAt), true
}

// TTFT is the wait from acceptance to the first non-empty content token. It is
// the dominant perceived-latency signal for streaming UIs.
func (t Timeline) TTFT() (time.Duration, bool) {
	if t.StartedAt.IsZero() || t.FirstTokenAt.IsZero() {
		return 0, false
	}
	return t.FirstTokenAt.Sub(t.StartedAt), true
}

// Latency is the full end-to-end wall-clock duration.
func (t Timeline) Latency() (time.Duration, bool) {
	if t.StartedAt.IsZero() || t.FinishedAt.IsZero() {
		return 0, false
	}
	return t.FinishedAt.Sub(t.StartedAt), true
}

// FullTPS is the full-request output rate: completion tokens divided by the
// end-to-end latency window. It includes TTFT and queue wait, matching the
// "full-request output rate" definition in the LLM serving benchmarks.
func FullTPS(completionTokens int, latency time.Duration) float64 {
	if completionTokens <= 0 || latency <= 0 {
		return 0
	}
	return float64(completionTokens) / latency.Seconds()
}

// DecodeTPS is the decode-only output rate: tokens after the first divided by
// the generation window (first token → finish). It isolates decode smoothness
// from prefill and queue stalls.
func DecodeTPS(completionTokens int, firstTokenAt, finishedAt time.Time) float64 {
	after := completionTokens - 1
	if after <= 0 {
		return 0
	}
	window := finishedAt.Sub(firstTokenAt)
	if window <= 0 {
		return 0
	}
	return float64(after) / window.Seconds()
}

// TPOT is time per output token over the decode window, in seconds/token. It
// is the request-level average counterpart to per-token inter-token latency.
func TPOT(completionTokens int, firstTokenAt, finishedAt time.Time) float64 {
	after := completionTokens - 1
	if after <= 0 {
		return 0
	}
	window := finishedAt.Sub(firstTokenAt)
	if window <= 0 {
		return 0
	}
	return window.Seconds() / float64(after)
}
