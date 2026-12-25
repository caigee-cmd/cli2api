package providers

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrorSource* identify where a structured upstream error originated. The
// values mirror the existing cooldown source vocabulary (upstream/gateway) and
// keep transport/client/worker origins distinguishable without changing the
// legacy Error type.
const (
	ErrorSourceUpstream  = "upstream"
	ErrorSourceGateway   = "gateway"
	ErrorSourceTransport = "transport"
	ErrorSourceClient    = "client"
	ErrorSourceWorker    = "worker"
)

// TypedUpstreamError is the structured provider error contract. It preserves
// the fields the executor needs for routing, cooldown, and failover decisions
// while remaining compatible with the historical *Error type.
//
// RetryAfter is kept as time.Duration for direct use by the executor. The JSON
// representation is intentionally left to encoding/json's duration encoding;
// callers that need seconds can use RetryAfterSeconds.
type TypedUpstreamError struct {
	Kind       string        `json:"kind"`
	Code       string        `json:"code,omitempty"`
	Source     string        `json:"source,omitempty"`
	Status     int           `json:"status,omitempty"`
	Message    string        `json:"message,omitempty"`
	Type       string        `json:"type,omitempty"`
	RetryAfter time.Duration `json:"retry_after,omitempty"`
	Failover   bool          `json:"failover"`
	Cause      error         `json:"-"`
}

// NewTypedUpstreamError constructs a structured error with explicit policy
// fields. Callers should prefer setting fields directly when only a subset is
// known; this helper is for the common case where every decision is known.
func NewTypedUpstreamError(kind, code, source string, status int, message string, retryAfter time.Duration, failover bool) *TypedUpstreamError {
	return &TypedUpstreamError{
		Kind:       kind,
		Code:       code,
		Source:     source,
		Status:     status,
		Message:    message,
		RetryAfter: retryAfter,
		Failover:   failover,
	}
}

func (e *TypedUpstreamError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Message) != "" {
		return e.Message
	}
	if strings.TrimSpace(e.Code) != "" {
		return e.Code
	}
	if strings.TrimSpace(e.Kind) != "" {
		return e.Kind
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return "upstream error"
}

// As lets errors.As adapt a legacy *Error to the structured contract without
// requiring callers to perform a manual conversion.
func (e *Error) As(target any) bool {
	if e == nil {
		return false
	}
	typedTarget, ok := target.(**TypedUpstreamError)
	if !ok {
		return false
	}
	*typedTarget = e.ToTypedUpstreamError()
	return true
}

// Is preserves the ErrUnsupported sentinel for structured capability errors
// even when a producer forgot to attach Cause.
func (e *TypedUpstreamError) Is(target error) bool {
	return e != nil && target == ErrUnsupported && e.Code == UnsupportedCapabilityCode
}

// As exposes the legacy projection directly to errors.As.
func (e *TypedUpstreamError) As(target any) bool {
	if e == nil {
		return false
	}
	legacyTarget, ok := target.(**Error)
	if !ok {
		return false
	}
	*legacyTarget = e.AsError()
	return true
}

// Unwrap exposes both the original cause (for errors.Is/As) and a legacy
// *Error projection. Existing executor code that only knows *providers.Error
// can therefore keep classifying structured errors without a flag day.
func (e *TypedUpstreamError) Unwrap() []error {
	if e == nil {
		return nil
	}
	out := make([]error, 0, 2)
	if e.Cause != nil {
		out = append(out, e.Cause)
	}
	if legacy := e.AsError(); legacy != nil {
		out = append(out, legacy)
	}
	return out
}

// RetryAfterSeconds returns the retry delay in whole seconds, rounded up so a
// positive sub-second delay never becomes a misleading zero.
func (e *TypedUpstreamError) RetryAfterSeconds() int {
	if e == nil || e.RetryAfter <= 0 {
		return 0
	}
	seconds := int64(e.RetryAfter / time.Second)
	if e.RetryAfter%time.Second != 0 {
		seconds++
	}
	return int(seconds)
}

// AsError projects the structured error onto the legacy Error shape. The
// conversion is intentionally lossless for all fields the legacy type carries;
// Source and Failover remain on TypedUpstreamError.
func (e *TypedUpstreamError) AsError() *Error {
	if e == nil {
		return nil
	}
	return &Error{
		Kind:       e.Kind,
		Status:     e.Status,
		Message:    e.Message,
		Code:       e.Code,
		Type:       e.Type,
		RetryAfter: e.RetryAfter,
	}
}

// LegacyError is an explicit-name alias for AsError.
func (e *TypedUpstreamError) LegacyError() *Error { return e.AsError() }

// ToTypedUpstreamError adapts the historical provider Error into the
// structured contract. Existing Error values did not carry source/failover, so
// conservative defaults are inferred from the kind and status.
func (e *Error) ToTypedUpstreamError() *TypedUpstreamError {
	if e == nil {
		return nil
	}
	source := ErrorSourceUpstream
	if strings.EqualFold(strings.TrimSpace(e.Kind), "canceled") {
		source = ErrorSourceClient
	}
	return &TypedUpstreamError{
		Kind:       e.Kind,
		Code:       e.Code,
		Source:     source,
		Status:     e.Status,
		Message:    e.Message,
		Type:       e.Type,
		RetryAfter: e.RetryAfter,
		Failover:   InferFailover(e.Kind, e.Status),
	}
}

// AsTypedUpstreamError extracts a structured error from err, adapting legacy
// *Error and worker HTTP status errors when necessary.
func AsTypedUpstreamError(err error) (*TypedUpstreamError, bool) {
	return TypedUpstreamErrorFromError(err)
}

// TypedUpstreamErrorFromError is the long-form alias for
// AsTypedUpstreamError.
func TypedUpstreamErrorFromError(err error) (*TypedUpstreamError, bool) {
	if err == nil {
		return nil, false
	}
	var typed *TypedUpstreamError
	if errors.As(err, &typed) && typed != nil {
		return typed, true
	}
	var legacy *Error
	if errors.As(err, &legacy) && legacy != nil {
		return legacy.ToTypedUpstreamError(), true
	}
	var workerStatus HTTPStatusError
	if errors.As(err, &workerStatus) {
		return &TypedUpstreamError{
			Kind:     "upstream",
			Code:     "worker_http_status",
			Source:   ErrorSourceWorker,
			Status:   workerStatus.Status,
			Message:  workerStatus.Error(),
			Failover: InferFailover("", workerStatus.Status),
			Cause:    err,
		}, true
	}
	return nil, false
}

// InferFailover provides the same conservative default used when adapting a
// legacy Error. Explicit TypedUpstreamError values always use their own
// Failover field; this helper is only for legacy callers.
func InferFailover(kind string, status int) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "invalid_request", "canceled":
		return false
	case "auth", "rate_limit", "unavailable", "not_ready", "quota", "model_not_available":
		return true
	}
	switch {
	case status == 401, status == 403, status == 408, status == 409, status == 429:
		return true
	case status >= 500:
		return true
	case status >= 400:
		return false
	default:
		return true
	}
}

// String makes TypedUpstreamError convenient in diagnostics without changing
// Error()'s client-facing message behavior.
func (e *TypedUpstreamError) String() string {
	if e == nil {
		return "<nil>"
	}
	return fmt.Sprintf("kind=%s code=%s source=%s status=%d failover=%t retry_after=%s message=%s",
		e.Kind, e.Code, e.Source, e.Status, e.Failover, e.RetryAfter, e.Error())
}
