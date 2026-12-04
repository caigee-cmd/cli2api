package quality

// TerminalFacts mirrors the delivery facts the gateway already records for a
// request. The string values reuse the request_logs vocabulary
// (done/error/eof/none; ok/error) so classification has one source of truth.
type TerminalFacts struct {
	UpstreamTerminal   string
	DownstreamTerminal string
	FlushState         string
	SawDone            bool
	Status             string
	CancellationSource string
}

// Verdict classifies one request's delivery completeness. It separates a
// client leaving early from an upstream cut-off or a lost terminal frame, so
// availability and loss-rate accounting do not treat every cancel as a
// gateway failure.
type Verdict string

const (
	VerdictComplete       Verdict = "complete"
	VerdictTruncated      Verdict = "truncated"
	VerdictUpstreamEOF    Verdict = "upstream_eof"
	VerdictDeliveryLost   Verdict = "delivery_lost"
	VerdictClientCanceled Verdict = "client_canceled"
	VerdictUnknown        Verdict = "unknown"
)

// ClassifyCompleteness derives the delivery verdict from terminal facts. The
// ordering matters: a client disconnect is not an upstream loss, and a
// downstream flush error outranks an otherwise clean upstream.
func ClassifyCompleteness(f TerminalFacts) Verdict {
	switch {
	case f.CancellationSource == "client_disconnect" || f.Status == "canceled":
		return VerdictClientCanceled
	case f.DownstreamTerminal == "error" || f.FlushState == "error":
		return VerdictDeliveryLost
	case f.UpstreamTerminal == "error":
		return VerdictTruncated
	case f.SawDone || f.DownstreamTerminal == "done" || f.UpstreamTerminal == "done":
		return VerdictComplete
	case f.UpstreamTerminal == "eof":
		return VerdictUpstreamEOF
	default:
		return VerdictUnknown
	}
}

// Lost reports whether the verdict counts against availability or the loss
// rate. Client cancellations and unobserved outcomes are not gateway losses.
func (v Verdict) Lost() bool {
	switch v {
	case VerdictTruncated, VerdictUpstreamEOF, VerdictDeliveryLost:
		return true
	default:
		return false
	}
}
