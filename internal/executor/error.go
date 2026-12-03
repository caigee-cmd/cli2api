package executor

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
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
		return e.Err.Error()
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
	return &ExecutionError{Classified: classified, Err: err}
}

// ClassifyUpstreamBody classifies a known upstream failure envelope.
func ClassifyUpstreamBody(status int, body string) error {
	classified := inspectUpstreamFailure(body).classify(status)
	classified.Source, classified.Phase = "provider_http", "response"
	classified.RequestState, classified.RequestSent = RequestStateSent, true
	return newUpstreamResponseError(classified)
}

// ClassifyStreamEvent returns nil for ordinary SSE events. Use this for both
// pre-dispatch probing and the relay so nested worker and Responses errors
// have the same meaning before and after the stream is exposed.
func ClassifyStreamEvent(eventName, data string) error {
	failure := inspectUpstreamFailure(data)
	event := strings.ToLower(strings.TrimSpace(eventName))
	if event != "error" && event != "response.failed" && !failure.recognized {
		return nil
	}
	classified := failure.classify(0)
	classified.Source, classified.Phase = "provider_sse", "stream_body"
	classified.RequestState, classified.RequestSent = RequestStateSent, true
	return newUpstreamResponseError(classified)
}

// An explicit upstream reply is distinct from a failed read. Keep that
// distinction through wrappers when the client disconnects at the same time.
type upstreamResponseError struct{ *ExecutionError }

func (e upstreamResponseError) Unwrap() error { return e.ExecutionError }

func newUpstreamResponseError(classified Classified) error {
	return upstreamResponseError{NewExecutionError(classified, nil)}
}

// dispatchCancellation treats an ambiguous read/open failure as cancellation
// only when the request context is actually done. An observed upstream reply
// (or a specific classification such as quota or rate limit) is still evidence
// about the selected account. A successful terminal result has no error.
func dispatchCancellation(ctx context.Context, err error, classified Classified) error {
	if ctx == nil || err == nil {
		return nil
	}
	cause := ctx.Err()
	if cause == nil {
		return nil
	}
	if requestContextDone(ctx, err) {
		return cause
	}
	var upstream upstreamResponseError
	if errors.As(err, &upstream) {
		return nil
	}
	switch classified.Kind {
	case "", accounts.KindCanceled, accounts.KindUnavailable:
		return cause
	default:
		return nil
	}
}

type upstreamFailure struct {
	raw, body  string
	status     int
	noFailover bool
	recognized bool
}

func inspectUpstreamFailure(raw string) upstreamFailure {
	raw = strings.TrimSpace(raw)
	f := upstreamFailure{raw: raw, body: raw}
	// Wrapper metadata remains authoritative even when the diagnostic lives
	// in a JSON string or an inner body. Bound traversal of wrappers.
	for depth := 0; depth < 8; depth++ {
		var value any
		if json.Unmarshal([]byte(f.body), &value) != nil {
			break
		}
		switch value := value.(type) {
		case string:
			f.body = strings.TrimSpace(value)
		case map[string]any:
			response, _ := value["response"].(map[string]any)
			typ, _ := value["type"].(string)
			if typ == "error" || typ == "response.failed" || value["error"] != nil || response["error"] != nil {
				f.recognized = true
			}
			for _, obj := range []map[string]any{value, nestedFailureObject(value, "error"), response, nestedFailureObject(response, "error")} {
				f.readMetadata(obj)
				f.readMetadata(nestedFailureObject(obj, "data"))
			}
			if _, isChatChunk := value["choices"]; !isChatChunk && !strings.HasPrefix(typ, "response.") {
				message, _ := value["message"].(string)
				f.recognized = f.recognized || value["code"] != nil || value["msgCode"] != nil || value["kind"] != nil || strings.TrimSpace(message) != ""
			}
			if value["body"] == nil || value["error"] != nil || response["error"] != nil {
				return f
			}
			inner, err := json.Marshal(value["body"])
			if err != nil {
				return f
			}
			f.body = string(inner)
		default:
			return f
		}
	}
	return f
}

func nestedFailureObject(obj map[string]any, field string) map[string]any {
	nested, _ := obj[field].(map[string]any)
	return nested
}

func (f *upstreamFailure) readMetadata(obj map[string]any) {
	if v, ok := obj["failover"].(bool); ok && !v {
		f.noFailover = true
	}
	if f.status != 0 {
		return
	}
	for _, key := range []string{"status", "status_code", "statusCode", "statusCodeValue"} {
		if status, err := strconv.Atoi(stringifyJSONCode(obj[key])); err == nil && status >= 400 && status <= 599 {
			f.status, f.recognized = status, true
			return
		}
	}
}

func (f upstreamFailure) classify(status int) Classified {
	if status == 0 {
		status = f.status
	}
	var retryAfter string
	if f.body != f.raw {
		if retry := retryAfterFromBody(f.raw, time.Now()); retry > 0 {
			retryAfter = retry.String()
		}
	}
	var failover string
	if f.noFailover {
		// An upstream can forbid switching; it cannot make a request-level
		// failure retryable against the executor's classification.
		failover = "0"
	}
	return Classify(status, f.body, retryAfter, "", failover)
}

// ErrStreamFirstFrameTimeout is returned after response headers arrived but no
// valid SSE frame followed within the independent first-frame window. The
// request is already on the wire, so this is never a failover signal.
var ErrStreamFirstFrameTimeout = errors.New("upstream sent response headers but no valid SSE frame")

// ErrClientDisconnected marks a downstream write failure: the client left
// before the terminal frame arrived. It is never evidence about the upstream
// account, even when the HTTP request context has not been canceled yet.
var ErrClientDisconnected = errors.New("client disconnected before terminal frame")

func ClientDisconnectError(cause error) error {
	classified := ClassifyContextDone(ErrClientDisconnected)
	return NewExecutionError(classified, cause)
}

// StreamIncompleteError is a mid-body stream that ended without [DONE].
func StreamIncompleteError() error {
	return newUnavailableStreamError("upstream_stream_incomplete", "stream ended before [DONE]", 502, nil)
}

// StreamReadError wraps a mid-body stream read failure. A deadline on the body
// is treated as an upstream timeout here; the executor's cancellation helper
// overrides it with context.Canceled only when the parent request is actually
// done. That keeps a live parent from being reported as a client cancellation.
func StreamReadError(err error) error {
	if err == nil {
		return StreamIncompleteError()
	}
	var execErr *ExecutionError
	if errors.As(err, &execErr) && execErr != nil {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		classified := upstreamTimeoutClassification(err, "stream_body")
		// The read happened after response headers, so the upstream request is
		// definitively sent even though the error text is a bare deadline.
		classified.RequestState, classified.RequestSent = RequestStateSent, true
		return NewExecutionError(classified, err)
	}
	var providerErr *providers.Error
	if errors.As(err, &providerErr) && providerErr != nil {
		return NewExecutionError(ClassifyError(err), err)
	}
	wrapped := newUnavailableStreamError("upstream_stream_interrupted", "stream read error: "+err.Error(), 502, err)
	var wrappedExec *ExecutionError
	if errors.As(wrapped, &wrappedExec) && wrappedExec != nil {
		// The bytes stopped arriving from the transport, not from a provider
		// error frame; the response headers had already arrived.
		wrappedExec.Classified.Source, wrappedExec.Classified.Phase = "transport", "stream_body"
		wrappedExec.Classified.RequestState, wrappedExec.Classified.RequestSent = RequestStateSent, true
	}
	return wrapped
}

func newUnavailableStreamError(code, message string, status int, cause error) error {
	classified := Classify(status, message, "", accounts.KindUnavailable, "")
	classified.Code = code
	classified.Message = message
	classified.Status = status
	classified.Type = "api_error"
	classified.Source, classified.Phase = "provider_sse", "stream_body"
	classified.RequestState, classified.RequestSent = RequestStateSent, true
	classified.Scope = "account"
	return NewExecutionError(classified, cause)
}

// ClassifyError is the single adapter-error policy used by execution and HTTP reporting.
func ClassifyError(err error) Classified {
	classified := classifyError(err)
	if classified.InternalRetries == 0 {
		classified.InternalRetries = providers.InternalRetriesOf(err)
	}
	return classified
}

func classifyError(err error) Classified {
	if err == nil {
		return Classify(0, "", "", accounts.KindUnavailable, "")
	}
	var execErr *ExecutionError
	if errors.As(err, &execErr) && execErr != nil {
		return execErr.Classified
	}
	// A streaming first-byte timeout means the request was written but no
	// response head arrived. The upstream may already be processing it, so a
	// replay could duplicate a non-idempotent turn. Report the timeout and let
	// the caller decide; do not rotate the account.
	if errors.Is(err, ErrStreamFirstFrameTimeout) {
		classified := upstreamTimeoutClassification(err, "stream_open")
		classified.Code = "stream_first_frame_timeout"
		classified.Message = err.Error()
		classified.Failover, classified.Cooldown = false, 0
		classified.RequestState, classified.RequestSent = RequestStateSent, true
		classified.Scope = "account"
		return classified
	}
	if errors.Is(err, providers.ErrFirstByteTimeout) {
		return Classified{
			Kind: accounts.KindUnavailable, Status: http.StatusGatewayTimeout,
			Failover: false, Cooldown: 0,
			Code: "first_byte_timeout", Message: err.Error(),
			Source: "provider_http", Phase: "stream_open",
			RequestState: RequestStateMaybeSent, RequestSent: true,
			RetryAfterSource: "default", Scope: "account",
		}
	}
	if errors.Is(err, context.Canceled) {
		return ClassifyContextDone(err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return upstreamTimeoutClassification(err, "response")
	}
	if isTimeoutError(err) {
		return upstreamTimeoutClassification(err, transportPhase(err))
	}
	if isTransportFailure(err) {
		// A dial or TLS handshake never reached the upstream; a reset or read
		// timeout may have. Both stay out of cooldown because the account's
		// credential, quota and rate-limit state are unknown, but the state
		// bit tells an operator (and a future replay policy) which one happened.
		state := transportSendState(err)
		return Classified{
			Kind: accounts.KindUnavailable, Status: http.StatusBadGateway,
			Failover: state == RequestStateNotSent, Cooldown: 0,
			Code: "upstream_unreachable", Type: "api_error",
			Message:      transportErrorMessage(err),
			Source:       "transport",
			Phase:        transportPhase(err),
			RequestState: state, RequestSent: state != RequestStateNotSent && state != RequestStateUnknown,
			Scope: "account",
		}
	}
	if providers.IsTLSVerifyError(err) {
		// Certificate verification is deterministic and shared by every
		// account: no failover, no cooldown, surface the hint as-is.
		return Classified{
			Kind: accounts.KindUnavailable, Status: http.StatusBadGateway,
			Failover: false, Code: providers.CodeTLSVerifyFailed,
			Type: "api_error", Message: err.Error(),
		}
	}
	var providerErr *providers.Error
	if !errors.As(err, &providerErr) || providerErr == nil {
		classified := Classify(0, err.Error(), "", "", "")
		classified.Source, classified.Phase = "adapter", "stream_body"
		classified.RequestState, classified.RequestSent = RequestStateSent, true
		return classified
	}
	message := strings.TrimSpace(providerErr.Message)
	if message == "" {
		message = providerErr.Error()
	}
	classified := Classify(providerErr.Status, message, "", providerKindHint(providerErr), "")
	classified.Source, classified.Phase = "adapter", providerPhase(providerErr)
	classified.RequestState, classified.RequestSent = RequestStateSent, true
	classified.InternalRetries = providerErr.InternalRetries
	if providerErr.Code != "" {
		classified.Code = providerErr.Code
		classified.ProviderCode = providerErr.Code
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
		classified.RetryAfter = providerErr.RetryAfter
		if classified.RetryAfter > 0 {
			classified.RetryAfterSource = "provider"
		}
		classified.Scope = "shared"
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
	switch classified.Kind {
	case accounts.KindRateLimit:
		switch {
		case providerErr.Code == "4011" && providerErr.RetryAfter <= 0:
			classified.Cooldown = 5 * time.Minute
		case providerErr.RetryAfter > 0:
			classified.Cooldown = providerErr.RetryAfter
			if classified.Cooldown < 30*time.Second {
				classified.Cooldown = 30 * time.Second
			}
		}
	case accounts.KindQuota:
		// A parsed upstream reset replaces the local-midnight fallback.
		// Quota stays account-wide; Classify already marks it for failover.
		if providerErr.RetryAfter > 0 {
			classified.Cooldown = providerErr.RetryAfter
		}
	}
	// The provider hint answers "when may the client retry" and must survive
	// the cooldown floor applied to this account.
	if providerErr.RetryAfter > 0 {
		classified.RetryAfter = providerErr.RetryAfter
		classified.RetryAfterSource = "provider"
	} else if classified.Cooldown > 0 {
		classified.RetryAfter = classified.Cooldown
		classified.RetryAfterSource = "default"
	} else {
		classified.RetryAfter = 0
		classified.RetryAfterSource = ""
	}
	if classified.Scope == "" {
		classified.Scope = failureScope(classified.Kind, classified.Code)
	}
	return classified
}

// ClassifyContextDone classifies a failure whose cause is the caller's request
// context. It must be used instead of ClassifyError(ctx.Err()) so a gateway
// deadline is never mistaken for an upstream timeout.
func ClassifyContextDone(err error) Classified {
	code := "request_canceled"
	if errors.Is(err, context.DeadlineExceeded) {
		code = "request_deadline_exceeded"
	}
	return Classified{
		Kind: accounts.KindCanceled, Status: 499, Failover: false,
		Code: code, Message: err.Error(),
		Source: "client", Phase: "request", Scope: "request",
		RequestState: RequestStateUnknown,
	}
}

// upstreamTimeoutClassification is a timeout inside an adapter or transport
// whose parent request is still alive. The request may already be on the wire,
// so it is never replayed on another account.
func upstreamTimeoutClassification(err error, phase string) Classified {
	state := transportSendState(err)
	if state == "" || state == RequestStateNotSent {
		// A pure context deadline carries no net.OpError; the adapter had
		// already started the call, so treat it as possibly sent.
		state = RequestStateMaybeSent
	}
	return Classified{
		Kind: accounts.KindUnavailable, Status: http.StatusGatewayTimeout,
		Failover: false, Cooldown: 0, Code: "upstream_timeout",
		Message: transportErrorMessage(err),
		Source:  "transport", Phase: phase,
		RequestState: state, RequestSent: state == RequestStateSent,
		Scope: "account", RetryAfterSource: "default",
	}
}

// providerKindHint maps an explicit provider error type to the shared kind
// vocabulary. An empty result leaves Classify's own text/status inference
// untouched, so a typed hint never masks a quota or model message.
func providerKindHint(pe *providers.Error) string {
	if pe == nil {
		return ""
	}
	if pe.Kind != "" {
		return pe.Kind
	}
	switch strings.ToLower(strings.TrimSpace(pe.Type)) {
	case "invalid_request_error", "invalid_request", "bad_request":
		return accounts.KindInvalidRequest
	case "rate_limit_error", "rate_limit_exceeded", "too_many_requests":
		return accounts.KindRateLimit
	case "authentication_error", "permission_error", "unauthorized":
		return accounts.KindAuth
	case "insufficient_quota", "quota_exceeded":
		return accounts.KindQuota
	}
	return ""
}

func providerPhase(pe *providers.Error) string {
	if pe != nil && pe.Status == 0 {
		return "stream_body"
	}
	return "response"
}

// transportSendState distinguishes a connection that never carried the request
// from one that may have. A *url.Error wrapping *net.OpError is common:
// http.Client reports the outer operation as "Post", while the inner OpError
// still says "dial" when the connection was never established.
func transportSendState(err error) string {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return RequestStateNotSent
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		switch strings.ToLower(strings.TrimSpace(opErr.Op)) {
		case "dial", "proxyconnect":
			return RequestStateNotSent
		case "write":
			return RequestStateMaybeSent
		case "read":
			return RequestStateSent
		}
	}
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "tls handshake") || strings.Contains(message, "x509") {
		return RequestStateNotSent
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		switch strings.ToLower(strings.TrimSpace(urlErr.Op)) {
		case "dial", "proxyconnect":
			return RequestStateNotSent
		}
		if strings.Contains(strings.ToLower(urlErr.Error()), "connection refused") {
			return RequestStateNotSent
		}
		// The outer operation is Post/Get, but the inner error did not prove
		// whether bytes were written.
		return RequestStateMaybeSent
	}
	return RequestStateUnknown
}

func transportMayHaveSent(err error) bool {
	return transportSendState(err) == RequestStateSent
}

func transportPhase(err error) string {
	switch transportSendState(err) {
	case RequestStateNotSent:
		return "connect"
	case RequestStateMaybeSent:
		return "request"
	default:
		return "response"
	}
}

func transportErrorMessage(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		// url.Error repeats the method and URL; exposing the URL can leak a
		// proxy host or account path into a client-facing message.
		return urlErr.Err.Error()
	}
	return err.Error()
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

// isTimeoutError reports a transport timeout (dial, TLS handshake, response
// header, body read) rather than a caller cancellation.
func isTimeoutError(err error) bool {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Timeout() {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
