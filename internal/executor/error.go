package executor

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/admission"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ExecutionError is the executor's final classified result. HTTP layers format
// it; they must not re-run Classify or invent failover/cooldown policy.
type ExecutionError struct {
	Classified Classified
	Err        error
}

func (e *ExecutionError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		// Prefer the sanitized classified message when present; otherwise
		// redact credential shapes from the wrapped error before it reaches
		// attempt history or console logs.
		if e.Classified.Message != "" {
			return e.Classified.Message
		}
		return truncateErr(e.Err.Error())
	}
	if e.Classified.Message != "" {
		return e.Classified.Message
	}
	return e.Classified.Code
}

func (e *ExecutionError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func NewExecutionError(classified Classified, err error) *ExecutionError {
	if classified.RetryAfter <= 0 {
		classified.RetryAfter = classified.Cooldown
	}
	return &ExecutionError{Classified: sanitizeClassified(classified), Err: err}
}

// sanitizeClassified strips credential shapes from Message before the value
// reaches API clients, request logs, or attempt history. Applied at the
// executor boundary so every provider Classify path is covered once.
func sanitizeClassified(classified Classified) Classified {
	classified.Message = providers.RedactUpstreamBody(classified.Message, 500)
	return classified
}

// ClassifyUpstreamBody classifies an upstream HTTP/SSE error body once.
func ClassifyUpstreamBody(status int, body string) error {
	return NewExecutionError(Classify(status, body, "", "", ""), nil)
}

// StreamIncompleteError reports an upstream stream without a valid completion.
func StreamIncompleteError() error {
	return newUnavailableStreamError("upstream_stream_incomplete", "upstream stream did not complete with a valid response", 502, nil)
}

// StreamReadError wraps a mid-body stream read failure.
func StreamReadError(err error) error {
	if err == nil {
		return StreamIncompleteError()
	}
	var execErr *ExecutionError
	if errors.As(err, &execErr) && execErr != nil {
		return err
	}
	var providerErr *providers.Error
	if errors.Is(err, providers.ErrStreamIdle) || errors.Is(err, providers.ErrFirstByteTimeout) {
		return NewExecutionError(ClassifyError(err), err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &providerErr) && providerErr != nil) {
		return NewExecutionError(ClassifyError(err), err)
	}
	return newUnavailableStreamError("upstream_stream_interrupted", "stream read error: "+err.Error(), 502, err)
}

func newUnavailableStreamError(code, message string, status int, cause error) error {
	classified := Classify(status, message, "", accounts.KindUnavailable, "")
	classified.Code = code
	classified.Message = message
	classified.Status = status
	classified.Type = "api_error"
	return NewExecutionError(classified, cause)
}

// ClassifyError is the single adapter-error policy used by execution and HTTP reporting.
func ClassifyError(err error) Classified {
	return sanitizeClassified(classifyErrorRaw(err))
}

func classifyErrorRaw(err error) Classified {
	if err == nil {
		return Classify(0, "", "", accounts.KindUnavailable, "")
	}
	var execErr *ExecutionError
	if errors.As(err, &execErr) && execErr != nil {
		return execErr.Classified
	}
	var admissionErr *admission.Error
	if errors.As(err, &admissionErr) && admissionErr != nil {
		kind := accounts.KindUnavailable
		if admissionErr.HTTPStatus() == http.StatusTooManyRequests {
			kind = accounts.KindRateLimit
		}
		return Classified{
			Kind: kind, Status: admissionErr.HTTPStatus(), Failover: false,
			Cooldown: 0, RetryAfter: admissionErr.RetryAfter,
			Code: admissionErr.Code(), Type: "api_error", Message: admissionErr.Error(),
			Source: CooldownSourceGateway,
		}
	}
	// An idle stream is a different phase from a missing head, but both mean
	// the upstream stopped answering while the client is still waiting. Keep
	// distinct codes for diagnosis and fail over for both.
	if errors.Is(err, providers.ErrStreamIdle) {
		// Local stream guard: fail over without parking the seat. Adaptive
		// still records the miss; inventing a cooldown would look like an
		// upstream rate limit the official API never returned.
		return Classified{
			Kind: accounts.KindUnavailable, Status: http.StatusBadGateway,
			Failover: true, Cooldown: 0, RetryAfter: 5 * time.Second,
			Code: "stream_idle_timeout", Message: err.Error(),
			Source: CooldownSourceGateway,
		}
	}
	if errors.Is(err, providers.ErrNonStreamTimeout) {
		return Classified{
			Kind: accounts.KindUnavailable, Status: http.StatusBadGateway,
			Failover: true, Cooldown: 0, RetryAfter: 5 * time.Second,
			Code: "nonstream_timeout", Message: err.Error(),
			Source: CooldownSourceGateway,
		}
	}
	// A streaming first-byte timeout is an upstream hang, not a client cancel:
	// the parent request is still alive, the upstream just never answered.
	// Fail over without parking the seat so sibling models keep serving.
	if errors.Is(err, providers.ErrFirstByteTimeout) {
		return Classified{
			Kind: accounts.KindUnavailable, Status: http.StatusBadGateway,
			Failover: true, Cooldown: 0, RetryAfter: 10 * time.Second,
			Code: "first_byte_timeout", Message: err.Error(),
			Source: CooldownSourceGateway,
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return Classified{
			Kind: accounts.KindCanceled, Status: 499, Failover: false,
			Code: "request_canceled", Message: err.Error(),
			Source: CooldownSourceGateway,
		}
	}
	if errors.Is(err, providers.ErrUnsupported) {
		// Capability gap on this adapter/path — not account health. Match the
		// stream special-case: no cooldown, no failover stampede.
		return Classified{
			Kind: accounts.KindInvalidRequest, Status: http.StatusBadRequest,
			Failover: false, Cooldown: 0, RetryAfter: 0,
			Code: providers.UnsupportedCapabilityCode, Message: err.Error(),
			Source: CooldownSourceGateway,
		}
	}
	// A non-stream Responses collection surfaces a terminal response.failed
	// event as this typed error carrying the raw event payload. Classify the
	// nested response.error payload instead of treating the whole event text
	// as an opaque message (which loses kind, status, code, and cooldown).
	var responsesFailure *translate.ResponsesStreamFailure
	if errors.As(err, &responsesFailure) && responsesFailure != nil {
		return Classify(0, responsesFailure.Body, "", "", "")
	}
	if errors.Is(err, translate.ErrResponsesIncomplete) {
		// Same semantic as the stream relay's missing terminator: an upstream
		// cut, not an account fault. Fail over without parking the account.
		return Classified{
			Kind: accounts.KindUnavailable, Status: http.StatusBadGateway,
			Failover: true, Cooldown: 0, RetryAfter: 0,
			Code: "upstream_stream_incomplete", Type: "api_error",
			Message: err.Error(), Source: CooldownSourceUpstream,
		}
	}
	if providers.IsTLSVerifyError(err) {
		// Certificate verification is deterministic and shared by every
		// account. net/http wraps x509 verification errors in *url.Error, so
		// this check must precede generic transport failover classification.
		return Classified{
			Kind: accounts.KindUnavailable, Status: http.StatusBadGateway,
			Failover: false, Code: providers.CodeTLSVerifyFailed,
			Type: "api_error", Message: err.Error(),
		}
	}
	if isTransportFailure(err) {
		// The request never reached one upstream: a dial, TLS handshake, or
		// reset failure says nothing about that account's credential, quota,
		// or rate limit. Do not cool it down, but do try the remaining
		// accounts: a per-account egress route or proxy can be broken while
		// another account still works. The loop stops early only when the
		// request itself is non-retryable, so an all-account transport outage
		// still ends with a clean upstream_unreachable response.
		return Classified{
			Kind: accounts.KindUnavailable, Status: http.StatusBadGateway,
			Failover: true, Cooldown: 0, Code: "upstream_unreachable", Type: "api_error",
			Message: err.Error(),
		}
	}
	var providerErr *providers.Error
	if !errors.As(err, &providerErr) || providerErr == nil {
		return Classify(0, err.Error(), "", "", "")
	}
	message := strings.TrimSpace(providerErr.Message)
	if message == "" {
		message = providerErr.Error()
	}
	if providerErr.Kind == accounts.KindCanceled {
		// An upstream 499/canceled answer is not an account failure: never
		// cool or rotate for it, and attribute the cancellation locally.
		return Classified{
			Kind: accounts.KindCanceled, Status: 499, Failover: false,
			Code:    firstNonEmpty(providerErr.Code, "request_canceled"),
			Type:    firstNonEmpty(providerErr.Type, "api_error"),
			Message: message, Source: CooldownSourceGateway,
		}
	}
	classified := Classify(providerErr.Status, message, "", providerErr.Kind, "")
	if classified.Source == "" {
		classified.Source = CooldownSourceUpstream
	}
	if providerErr.Code != "" {
		classified.Code = providerErr.Code
	}
	if providerErr.Type != "" {
		classified.Type = providerErr.Type
	}
	if providerErr.Message != "" {
		classified.Message = providerErr.Message
	}
	switch providerErr.Code {
	case providers.CodeUpstreamQueued:
		// Model-level queue: the account is fine and another account would
		// queue the same way (and break session affinity). No cooldown, no
		// failover; pass the upstream retryAfterSeconds through.
		classified.Kind = accounts.KindRateLimit
		classified.Status = http.StatusTooManyRequests
		classified.Failover = false
		classified.Cooldown = 0
		classified.RetryAfter = clampRetryAfter(providerErr.RetryAfter)
		return classified
	case providers.CodeClientVersionTooLow:
		classified.Failover = false
		classified.Cooldown = 0
		classified.RetryAfter = 0
		return classified
	case providers.CodeUpstreamImageConversionTimeout:
		// Same-account retry already happened inside the Qoder Direct client.
		// Do not rotate or cool the account for a provider image conversion TTL.
		classified.Failover = false
		classified.Cooldown = 0
		classified.RetryAfter = 0
		return classified
	}
	if providerErr.Code == "upstream_empty" {
		// A heartbeat-only upstream stream says nothing about the account's
		// health: the credential, quota, and rate-limit state are all fine, and
		// the same account may succeed on the very next request. Fail over so
		// another account serves the turn, but never cool this one down.
		classified.Failover = true
		classified.Cooldown = 0
	}
	if providerErr.Code == providers.CodeStreamTruncated {
		// The upstream answered 200 and then ended the stream without a
		// protocol terminal event (content delivered or not). Same reasoning as
		// upstream_empty: the cut is on the upstream or transport side, not a
		// credential, quota, or rate-limit problem, so the account stays
		// routable. Cooldown must be exactly 0 here: repeated unavailable
		// failures of the same kind climb nextBackoffCooldown's exponential
		// ladder, whose 30s floor kicks in from the third consecutive failure —
		// which is exactly how one cut stream turned into a burst of "all
		// accounts are cooling down" on a single-account route. The abort is
		// logged as a failure by the gateway, so the operator still sees it —
		// no cooldown is needed to make it visible.
		classified.Failover = true
		classified.Cooldown = 0
		classified.RetryAfter = 0
	}
	switch classified.Kind {
	case accounts.KindRateLimit:
		switch {
		case providerErr.Code == "4011" && providerErr.RetryAfter <= 0:
			// Trae 4011 is a provider-declared hard rate limit; do not burn
			// a second request on the same account/model merely to cross a
			// soft-open threshold.
			classified.Hard = true
			classified.Cooldown = 5 * time.Minute
		case providerErr.RetryAfter > 0:
			// An explicit reset time (for example WorkBuddy 6004) is
			// authoritative. The first failure must park this model for
			// the full hint instead of testing it again inside the
			// circuit window.
			classified.Hard = true
			if providerErr.Code == "6004" {
				classified.Cooldown = clampWorkBuddyReset(providerErr.RetryAfter)
			} else {
				classified.Cooldown = clampRetryAfter(providerErr.RetryAfter)
			}
			if classified.Cooldown < 30*time.Second {
				classified.Cooldown = 30 * time.Second
			}
		}
	case accounts.KindQuota:
		// A parsed upstream reset replaces the local-midnight fallback.
		// Quota stays account-wide; Classify already marks it for failover.
		if providerErr.RetryAfter > 0 {
			classified.Cooldown = providerErr.RetryAfter
			if classified.Cooldown > maxQuotaRetryAfter {
				classified.Cooldown = maxQuotaRetryAfter
			}
		}
	}
	classified.RetryAfter = classified.Cooldown
	return classified
}

// isTransportFailure reports whether err is a connection-level failure (dial,
// TLS handshake, reset) rather than an answer from the upstream. http.Client
// reports every such failure as *url.Error; a response that arrived comes back
// with no error at all, so an upstream 502 whose body merely quotes
// "TLS handshake timeout" is not mistaken for one.
func isTransportFailure(err error) bool {
	var urlErr *url.Error
	return errors.As(err, &urlErr)
}
