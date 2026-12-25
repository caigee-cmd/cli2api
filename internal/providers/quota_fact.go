package providers

import (
	"fmt"
	"strings"
)

// QuotaConfidence is the provenance confidence of a quota observation. An
// unknown observation is deliberately distinct from a confirmed zero balance.
type QuotaConfidence string

const (
	QuotaConfidenceConfirmed QuotaConfidence = "confirmed"
	QuotaConfidenceEstimated QuotaConfidence = "estimated"
	QuotaConfidenceUnknown   QuotaConfidence = "unknown"
)

func (c QuotaConfidence) Valid() bool {
	switch c {
	case QuotaConfidenceConfirmed, QuotaConfidenceEstimated, QuotaConfidenceUnknown:
		return true
	default:
		return false
	}
}

// Effective normalizes the zero value to unknown. This keeps a partially
// populated fact fail-closed instead of accidentally looking confirmed.
func (c QuotaConfidence) Effective() QuotaConfidence {
	if strings.TrimSpace(string(c)) == "" {
		return QuotaConfidenceUnknown
	}
	return c
}

func (c QuotaConfidence) IsConfirmed() bool { return c.Effective() == QuotaConfidenceConfirmed }

// QuotaFact is the provider-neutral, provenance-carrying quota record. Remaining
// and Total are pointers so an unknown value is absent rather than fabricated
// as zero. Windows and Packages reuse the existing provider quota shapes.
type QuotaFact struct {
	Unit           string          `json:"unit,omitempty"`
	Remaining      *float64        `json:"remaining,omitempty"`
	Total          *float64        `json:"total,omitempty"`
	Windows        []QuotaWindow   `json:"windows,omitempty"`
	Packages       []QuotaPackage  `json:"packages,omitempty"`
	ResetAt        string          `json:"reset_at,omitempty"`
	FetchedAt      string          `json:"fetched_at,omitempty"`
	Source         string          `json:"source,omitempty"`
	Confidence     QuotaConfidence `json:"confidence"`
	RawPayloadHash string          `json:"raw_payload_hash,omitempty"`
}

// Float64Ptr is a small helper for constructing explicit quota values.
func Float64Ptr(value float64) *float64 { return &value }

// UnknownQuotaFact constructs an unknown fact without inventing a zero value.
func UnknownQuotaFact(source string) QuotaFact {
	return QuotaFact{Source: source, Confidence: QuotaConfidenceUnknown}
}

// EffectiveConfidence returns the normalized confidence used by all safe
// accessors. Empty confidence is treated as unknown.
func (f QuotaFact) EffectiveConfidence() QuotaConfidence {
	return f.Confidence.Effective()
}

// IsUnknown reports whether the fact has no usable confidence. It does not
// inspect Remaining, because an unknown observation must never become zero.
func (f QuotaFact) IsUnknown() bool {
	return f.EffectiveConfidence() == QuotaConfidenceUnknown
}

// RemainingKnown returns a numeric remaining value only when the fact has a
// non-unknown confidence and the provider actually supplied a value.
func (f QuotaFact) RemainingKnown() (float64, bool) {
	if f.Remaining == nil || f.IsUnknown() {
		return 0, false
	}
	return *f.Remaining, true
}

// AuthoritativeRemaining returns a remaining value only for confirmed facts.
// Routing and exhaustion checks must use this accessor, never Remaining
// directly, so estimated/unknown facts cannot masquerade as capacity evidence.
func (f QuotaFact) AuthoritativeRemaining() (float64, bool) {
	if f.Remaining == nil || f.EffectiveConfidence() != QuotaConfidenceConfirmed {
		return 0, false
	}
	return *f.Remaining, true
}

// HasCapacityEvidence reports whether a confirmed fact proves positive
// remaining capacity. Unknown/estimated facts return false.
func (f QuotaFact) HasCapacityEvidence() bool {
	if remaining, ok := f.AuthoritativeRemaining(); ok {
		return remaining > 0
	}
	if f.EffectiveConfidence() != QuotaConfidenceConfirmed || f.Total == nil {
		return false
	}
	return *f.Total > 0
}

// Exhausted reports a confirmed zero/negative remaining balance. Unknown facts
// are never treated as exhausted, even if a raw value happened to be supplied.
func (f QuotaFact) Exhausted() bool {
	if f.EffectiveConfidence() != QuotaConfidenceConfirmed {
		return false
	}
	if f.Remaining != nil {
		return *f.Remaining <= 0
	}
	return f.Total != nil && *f.Total <= 0
}

// Validate checks the confidence domain. Empty confidence is accepted as the
// zero-value unknown state; every other non-enumerated value is rejected.
func (f QuotaFact) Validate() error {
	confidence := f.EffectiveConfidence()
	if !confidence.Valid() {
		return fmt.Errorf("quota confidence %q is invalid", f.Confidence)
	}
	return nil
}

// Clone returns a deep copy so callers cannot mutate shared quota facts or
// their slices/pointers.
func (f QuotaFact) Clone() QuotaFact {
	out := f
	if f.Remaining != nil {
		value := *f.Remaining
		out.Remaining = &value
	}
	if f.Total != nil {
		value := *f.Total
		out.Total = &value
	}
	out.Windows = append([]QuotaWindow(nil), f.Windows...)
	out.Packages = append([]QuotaPackage(nil), f.Packages...)
	return out
}
