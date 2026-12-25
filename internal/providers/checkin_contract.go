package providers

import (
	"fmt"
	"strings"
)

// CheckinStatus is the explicit state vocabulary for one check-in claim. It is
// intentionally separate from the legacy CheckinResult.Status strings, which
// also carry skipped/unknown for compatibility with existing callers.
type CheckinStatus string

const (
	CheckinStatusPending             CheckinStatus = "pending"
	CheckinStatusClaiming            CheckinStatus = "claiming"
	CheckinStatusSuccess             CheckinStatus = "success"
	CheckinStatusAlready             CheckinStatus = "already"
	CheckinStatusPendingVerification CheckinStatus = "pending_verification"
	CheckinStatusError               CheckinStatus = "error"
)

// CheckinSource values distinguish a real claim from a read-only status
// observation. Only a claim or a reliable recheck may establish claim time.
const (
	CheckinSourceClaim   = "claim"
	CheckinSourceStatus  = "status"
	CheckinSourceRecheck = "recheck"
)

func (s CheckinStatus) Valid() bool {
	switch s {
	case CheckinStatusPending, CheckinStatusClaiming, CheckinStatusSuccess,
		CheckinStatusAlready, CheckinStatusPendingVerification, CheckinStatusError:
		return true
	default:
		return false
	}
}

// IsTerminal reports whether this state ends the current claim attempt. Error
// may still be retried by a new attempt through Transition.
func (s CheckinStatus) IsTerminal() bool {
	return s == CheckinStatusSuccess || s == CheckinStatusAlready || s == CheckinStatusError
}

// CheckinContract is the provider-neutral fact for a check-in claim. Reward is
// zero when the provider did not report one; VerifiedAt is populated only from
// a real claim or reliable verification, never a status-only read.
type CheckinContract struct {
	Status            CheckinStatus `json:"status"`
	ProviderRequestID string        `json:"provider_request_id,omitempty"`
	Reward            float64       `json:"reward,omitempty"`
	VerifiedAt        string        `json:"verified_at,omitempty"`
	FailureReason     string        `json:"failure_reason,omitempty"`
	Message           string        `json:"message,omitempty"`
	Source            string        `json:"source,omitempty"`
}

func (c CheckinContract) Validate() error {
	if !c.Status.Valid() {
		return fmt.Errorf("checkin status %q is invalid", c.Status)
	}
	return nil
}

// CanWriteClaimTime enforces the distinction between a status-only read and a
// verified claim. A status-only "already" observation must never move the
// account's real check-in timestamp.
func (c CheckinContract) CanWriteClaimTime() bool {
	if c.Status != CheckinStatusSuccess && c.Status != CheckinStatusAlready {
		return false
	}
	if strings.TrimSpace(c.VerifiedAt) == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(c.Source), CheckinSourceStatus) {
		return false
	}
	return true
}

// CanTransition encodes the accepted check-in state machine. Same-state
// transitions are idempotent; success/already cannot be downgraded to a new
// claim attempt without a fresh record.
func (c CheckinContract) CanTransition(next CheckinStatus) bool {
	if !next.Valid() {
		return false
	}
	switch c.Status {
	case CheckinStatusPending:
		return next == CheckinStatusPending || next == CheckinStatusClaiming ||
			next == CheckinStatusPendingVerification || next == CheckinStatusError
	case CheckinStatusClaiming:
		return next == CheckinStatusClaiming || next == CheckinStatusSuccess ||
			next == CheckinStatusAlready || next == CheckinStatusPendingVerification ||
			next == CheckinStatusError
	case CheckinStatusPendingVerification:
		return next == CheckinStatusPendingVerification || next == CheckinStatusSuccess ||
			next == CheckinStatusAlready || next == CheckinStatusError
	case CheckinStatusError:
		return next == CheckinStatusError || next == CheckinStatusPending || next == CheckinStatusClaiming
	case CheckinStatusSuccess, CheckinStatusAlready:
		return next == c.Status
	default:
		return false
	}
}

// Transition validates and applies a state transition, returning a copy.
func (c CheckinContract) Transition(next CheckinStatus) (CheckinContract, error) {
	if !c.CanTransition(next) {
		return c, fmt.Errorf("invalid checkin transition %q -> %q", c.Status, next)
	}
	c.Status = next
	return c, nil
}

// CheckinContractFromResult adapts the legacy provider result into the
// explicit contract without inventing verification evidence. The caller must
// set VerifiedAt only when the claim/recheck actually verified it.
func CheckinContractFromResult(result CheckinResult, source string) CheckinContract {
	status := CheckinStatus(strings.ToLower(strings.TrimSpace(result.Status)))
	switch status {
	case CheckinStatusPending, CheckinStatusClaiming, CheckinStatusSuccess,
		CheckinStatusAlready, CheckinStatusPendingVerification, CheckinStatusError:
	case "skipped", "unknown":
		status = CheckinStatusPending
	default:
		status = CheckinStatusError
	}
	return CheckinContract{
		Status:            status,
		Reward:            result.RewardCredits,
		Message:           result.Message,
		Source:            source,
		ProviderRequestID: strings.TrimSpace(result.ProviderRequestID),
	}
}
