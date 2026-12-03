package executor

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

const maxRetryAfter = 10 * time.Minute
const minRateLimitCooldown = 30 * time.Second

type Classified struct {
	Kind     string
	Status   int
	Failover bool
	Cooldown time.Duration
	Code     string
	Type     string
	Message  string
	// PublicMessage, when set, is the only text allowed in a client-facing
	// error. Message stays the internal diagnostic for logs and operators.
	PublicMessage string
	RetryAfter    time.Duration
	// Model scopes the cooldown to one public model. When set, only that
	// model is cooled; the account keeps serving everything else.
	Model string

	// Failure facts. They describe where a failure happened; the fields above
	// are the policy derived from them. Keeping both makes it possible to
	// change retry/cooldown rules without losing the upstream evidence.
	//
	// Source is one of: client, provider_http, provider_sse, adapter, worker,
	// transport, gateway.
	Source string
	// Phase is one of: prepare, connect, request, response, stream_open,
	// stream_body, collect.
	Phase string
	// RequestState distinguishes a request that provably never left this
	// process from one that may have reached the upstream. Only "not_sent"
	// permits a replay of a non-idempotent chat turn.
	RequestState string
	// RequestSent is retained for older readers; RequestState is authoritative.
	RequestSent bool
	// ProviderCode preserves the provider-native code (for example 10605 or
	// invalid_request_error) after normalization into Code.
	ProviderCode string
	// RetryAfterSource records where RetryAfter came from: header, body,
	// provider, default, or empty when no hint was available.
	RetryAfterSource string
	// Scope is the blast radius of the failure: request, model, account, or
	// shared. It decides what a cooldown may touch; it is not the same thing
	// as Failover.
	Scope string
	// InternalRetries counts adapter-internal upstream replays that happened
	// before this failure. They are part of the request budget even though
	// they are not executor route attempts.
	InternalRetries int
}

// Request state values. They answer "may this request have reached the
// upstream", not "did the upstream answer".
const (
	RequestStateNotSent   = "not_sent"
	RequestStateMaybeSent = "maybe_sent"
	RequestStateSent      = "sent"
	RequestStateUnknown   = "unknown"
)

// backoffFloor and backoffCeiling bound the exponential backoff applied to
// repeated failures of the same kind. A first failure still uses the
// classifier's own duration; backoff only extends it on repeats.
const (
	backoffFloor    = 30 * time.Second
	backoffCeiling  = 6 * time.Hour
	backoffMaxLevel = BackoffMaxLevel
)

func nextBackoffCooldown(base time.Duration, level int) (time.Duration, int) {
	if level < 0 {
		level = 0
	}
	if level >= backoffMaxLevel {
		return backoffCeiling, level
	}
	multiplier := time.Duration(1) << level
	next := base * multiplier
	if next < backoffFloor {
		next = backoffFloor
	}
	if next >= backoffCeiling {
		return backoffCeiling, level
	}
	return next, level + 1
}

func ParseRetryAfter(raw string, fallback time.Duration) time.Duration {
	if parsed := parseRetryAfterValue(raw, time.Now()); parsed > 0 {
		return clampRetryAfter(parsed)
	}
	return clampRetryAfter(fallback)
}

func ParseRetryAfterHint(body, header string, fallback time.Duration) time.Duration {
	hint, _ := retryAfterHint(body, header)
	if hint > 0 {
		return hint
	}
	return clampRetryAfter(fallback)
}

// retryAfterHint reports the upstream wait together with its provenance so a
// cooldown default cannot silently replace a real Retry-After.
func retryAfterHint(body, header string) (time.Duration, string) {
	now := time.Now()
	if parsed := parseRetryAfterValue(header, now); parsed > 0 {
		return clampRetryAfter(parsed), "header"
	}
	if parsed := retryAfterFromBody(body, now); parsed > 0 {
		return clampRetryAfter(parsed), "body"
	}
	return 0, ""
}

func parseRetryAfterValue(raw string, now time.Time) time.Duration {
	text := strings.TrimSpace(raw)
	if text == "" {
		return 0
	}
	if duration, err := time.ParseDuration(text); err == nil && duration > 0 {
		return duration
	}
	if value, err := strconv.ParseFloat(text, 64); err == nil && value > 0 {
		if value >= 1e12 && value < 1e14 {
			return time.Unix(0, int64(value)*int64(time.Millisecond)).Sub(now)
		}
		if value >= 1e9 && value < 1e11 {
			return time.Unix(int64(value), 0).Sub(now)
		}
		return time.Duration(value * float64(time.Second))
	}
	if parsed, err := http.ParseTime(text); err == nil {
		return parsed.Sub(now)
	}
	if parsed, err := time.Parse(time.RFC3339, text); err == nil {
		return parsed.Sub(now)
	}
	return 0
}

func clampRetryAfter(value time.Duration) time.Duration {
	if value <= 0 {
		return 0
	}
	if value > maxRetryAfter {
		return maxRetryAfter
	}
	return value
}

func retryAfterFromBody(body string, now time.Time) time.Duration {
	var value any
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &value) != nil {
		return 0
	}
	return retryAfterFromJSON(value, now)
}

func retryAfterFromJSON(value any, now time.Time) time.Duration {
	switch current := value.(type) {
	case map[string]any:
		for _, wanted := range []string{"retry_after", "retryafter", "quotaresetdelay", "resets_in_seconds", "resets_at", "reset_at"} {
			for key, raw := range current {
				if strings.ToLower(strings.TrimSpace(key)) != wanted {
					continue
				}
				if hint := parseRetryAfterJSONValue(raw, now); hint > 0 {
					return hint
				}
			}
		}
		for _, raw := range current {
			if hint := retryAfterFromJSON(raw, now); hint > 0 {
				return hint
			}
		}
	case []any:
		for _, raw := range current {
			if hint := retryAfterFromJSON(raw, now); hint > 0 {
				return hint
			}
		}
	case string:
		var nested any
		if json.Unmarshal([]byte(strings.TrimSpace(current)), &nested) == nil {
			return retryAfterFromJSON(nested, now)
		}
	}
	return 0
}

func parseRetryAfterJSONValue(value any, now time.Time) time.Duration {
	switch current := value.(type) {
	case string:
		return parseRetryAfterValue(current, now)
	case float64:
		return parseRetryAfterValue(strconv.FormatFloat(current, 'f', -1, 64), now)
	case json.Number:
		return parseRetryAfterValue(current.String(), now)
	default:
		return 0
	}
}

func Classify(status int, body, retryAfter, kindHint, failoverHint string) Classified {
	msg, code, typ, nestedKind := extractError(body)
	kind := strings.TrimSpace(firstNonEmpty(kindHint, nestedKind))
	lower := strings.ToLower(msg + " " + code + " " + typ)
	hint, hintSource := retryAfterHint(body, retryAfter)
	catalogUnavailable := strings.Contains(lower, "model_catalog_unavailable") ||
		strings.Contains(lower, "dynamic model catalog is unavailable") ||
		strings.Contains(lower, "model catalog unavailable")
	if kind == "" {
		switch {
		case quotaLike(lower, code, typ):
			kind = KindQuota
		case modelNotAvailableLike(lower, code):
			kind = KindModelNotAvailable
		case notReadyLike(lower):
			kind = KindNotReady
		case IsInvalidRequestText(lower):
			kind = KindInvalidRequest
		case authLike(lower) && !quotaLike(lower, code, typ) && !rateLike(lower):
			kind = KindAuth
		case rateLike(lower) || code == "429" || status == 429:
			kind = KindRateLimit
		case status == 401 || status == 403:
			kind = KindAuth
		case strings.EqualFold(typ, "invalid_request_error") || code == "invalid_request" || status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
			// A 400/422 that is not quota, model, readiness, rate limiting or
			// moderation is a request problem. Cooling the account for it made
			// a malformed client call look like an unhealthy upstream.
			kind = KindInvalidRequest
		default:
			kind = KindUnavailable
		}
	}
	if promptLimitLike(lower) {
		kind = KindInvalidRequest
	}
	if kind == KindAuth && quotaLike(lower, code, typ) {
		kind = KindQuota
	}
	if kind == KindRateLimit && quotaLike(lower, code, typ) {
		kind = KindQuota
	}

	out := Classified{Kind: kind, Message: strings.TrimSpace(msg), Code: firstNonEmpty(code, kind), Type: firstNonEmpty(typ, "api_error")}
	switch kind {
	case KindQuota:
		out.Status = 429
		// Quota is per account: another account in the pool can still serve
		// the request, so cool this one down and let the executor fail over.
		// When every account is exhausted the route itself stops with
		// insufficient_quota (see quotaBlockedMessage / coolingPickError).
		out.Failover = true
		out.Cooldown = NextLocalMidnightCooldown()
		out.Code = firstNonEmpty(code, "insufficient_quota")
		out.Type = "insufficient_quota"
	case KindRateLimit:
		out.Status = 429
		if code == providers.CodeUpstreamQueued {
			// Model-level upstream queue (Qoder 10605): the account is healthy
			// and every account would queue the same way, so do not cool it or
			// fail over (which would also break session affinity). Relay the
			// upstream retry hint so the client backs off. This mirrors the
			// ClassifyError(*providers.Error) path for the buffered chat path.
			out.Failover = false
			out.Cooldown = 0
			out.RetryAfter = hint
			break
		}
		out.Failover = true
		out.Cooldown = hint
		if out.Cooldown <= 0 {
			out.Cooldown = 60 * time.Second
		}
		if out.Cooldown < minRateLimitCooldown {
			out.Cooldown = minRateLimitCooldown
		}
	case KindAuth:
		if status == 401 {
			out.Status = 401
		} else {
			out.Status = 403
		}
		out.Failover = true
		out.Cooldown = hint
		if out.Cooldown <= 0 {
			out.Cooldown = 30 * time.Second
		}
		out.Code = firstNonEmpty(code, "unauthorized")
	case KindNotReady:
		out.Status = 503
		out.Failover = true
		out.Cooldown = hint
		if out.Cooldown <= 0 {
			out.Cooldown = 10 * time.Second
		}
		out.Code = firstNonEmpty(code, "not_ready")
	case KindInvalidRequest:
		// Request content the upstream rejected; retrying on another account
		// cannot succeed, and the account itself is healthy.
		if promptLimitLike(lower) {
			out.Status = 400
		} else {
			out.Status = status
			if out.Status < 400 {
				out.Status = 400
			}
		}
		out.Failover = false
		out.Cooldown = 0
		out.Type = firstNonEmpty(typ, "invalid_request_error")
		out.Code = firstNonEmpty(code, "invalid_request")
	case KindModelNotAvailable:
		// The account is healthy; a stale catalog may still need a retry
		// on another account. Never cool the account down.
		out.Status = 400
		out.Failover = true
		out.Cooldown = 0
		out.Type = firstNonEmpty(typ, "invalid_request_error")
		out.Code = firstNonEmpty(code, "model_not_available")
		if catalogUnavailable {
			out.Status = 503
			out.Type = "api_error"
			out.Code = "model_catalog_unavailable"
		}
	default:
		if status >= 500 {
			out.Status = status
		} else if status >= 400 {
			out.Status = status
		} else {
			out.Status = 502
		}
		out.Failover = true
		out.Cooldown = hint
		if out.Cooldown <= 0 {
			out.Cooldown = 15 * time.Second
		}
		out.Code = firstNonEmpty(code, "upstream_error")
	}
	if failoverHint == "0" {
		out.Failover = false
	} else if failoverHint == "1" {
		out.Failover = true
	}
	// A real upstream wait survives the local cooldown floor: the client hint
	// answers "when may I retry", while Cooldown answers "when may this
	// account serve again". They are related but not identical.
	out.RetryAfterSource = hintSource
	if hint > 0 {
		out.RetryAfter = hint
	} else if out.Cooldown > 0 {
		out.RetryAfter = out.Cooldown
		out.RetryAfterSource = "default"
	} else {
		out.RetryAfter = 0
		out.RetryAfterSource = ""
	}
	out.ProviderCode = firstNonEmpty(code, typ)
	out.Scope = failureScope(out.Kind, out.Code)
	if out.Message == "" {
		out.Message = out.Code
	}
	return out
}

// failureScope states what a failure may affect. It never implies failover:
// a model-scoped 429 can rotate to another model member without cooling the
// whole account, and a request-scoped 400 cools nothing at all.
func failureScope(kind, code string) string {
	switch kind {
	case KindQuota, KindAuth, KindNotReady, KindUnavailable:
		return "account"
	case KindRateLimit:
		if code == providers.CodeUpstreamQueued {
			return "shared"
		}
		return "model"
	case KindModelNotAvailable:
		return "model"
	case KindInvalidRequest, KindCanceled:
		return "request"
	default:
		return "account"
	}
}

func extractError(body string) (msg, code, typ, kind string) {
	text := strings.TrimSpace(body)
	if text == "" {
		return "", "", "", ""
	}
	var parsed map[string]any
	if json.Unmarshal([]byte(text), &parsed) == nil {
		errObj, _ := parsed["error"].(map[string]any)
		if errObj == nil {
			if response, ok := parsed["response"].(map[string]any); ok {
				errObj, _ = response["error"].(map[string]any)
			}
		}
		if errObj != nil {
			msg, _ = errObj["message"].(string)
			if msg == "" {
				msg, _ = errObj["msg"].(string)
			}
			code = stringifyJSONCode(errObj["code"])
			typ, _ = errObj["type"].(string)
			kind, _ = errObj["kind"].(string)
			if data, ok := errObj["data"].(map[string]any); ok {
				if msg == "" {
					msg, _ = data["message"].(string)
					if msg == "" {
						msg, _ = data["msg"].(string)
					}
				}
				if code == "" {
					code = stringifyJSONCode(data["code"])
				}
				if typ == "" {
					typ, _ = data["type"].(string)
				}
				if kind == "" {
					kind, _ = data["kind"].(string)
				}
			}
			return msg, code, typ, kind
		}
		if m, ok := parsed["message"].(string); ok {
			msg = m
		}
		code = stringifyJSONCode(parsed["code"])
		if t, ok := parsed["type"].(string); ok {
			typ = t
		}
		if k, ok := parsed["kind"].(string); ok {
			kind = k
		}
		if msg != "" || code != "" {
			return msg, code, typ, kind
		}
		if nested, ok := parsed["body"]; ok {
			switch value := nested.(type) {
			case string:
				if innerMsg, innerCode, innerType, innerKind := extractError(value); innerMsg != "" || innerCode != "" {
					return innerMsg, innerCode, innerType, innerKind
				}
			case map[string]any:
				encoded, err := json.Marshal(value)
				if err == nil {
					if innerMsg, innerCode, innerType, innerKind := extractError(string(encoded)); innerMsg != "" || innerCode != "" {
						return innerMsg, innerCode, innerType, innerKind
					}
				}
			}
		}
	}
	return text, "", "", ""
}

func stringifyJSONCode(v any) string {
	switch c := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(c)
	case float64:
		return strconv.FormatFloat(c, 'f', -1, 64)
	case json.Number:
		return strings.TrimSpace(c.String())
	default:
		return ""
	}
}

func quotaLike(lower, code, typ string) bool {
	if code == "insufficient_quota" || typ == "insufficient_quota" || code == "1005" || code == "4008" || code == "14018" {
		return true
	}
	return strings.Contains(lower, "insufficient_quota") ||
		strings.Contains(lower, "exceeded your current quota") ||
		strings.Contains(lower, "额度已用尽") ||
		strings.Contains(lower, "额度用尽") ||
		strings.Contains(lower, "购买加量包")
}

func promptLimitLike(lower string) bool {
	return IsPromptLimitText(lower)
}

func rateLike(lower string) bool {
	return strings.Contains(lower, "too many requests") ||
		strings.Contains(lower, "rate limit") ||
		strings.Contains(lower, "rate-limit") ||
		strings.Contains(lower, "response code=429") ||
		strings.Contains(lower, "resource_exhausted") ||
		strings.Contains(lower, "rate_limit_exceeded") ||
		strings.Contains(lower, "account busy") ||
		strings.Contains(lower, "in-flight")
}

func authLike(lower string) bool {
	return strings.Contains(lower, "null pointer") ||
		strings.Contains(lower, "forbidden") ||
		strings.Contains(lower, "duplicate request") ||
		strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "401") ||
		strings.Contains(lower, "403") ||
		strings.Contains(lower, "credential") ||
		strings.Contains(lower, "refresh token") ||
		strings.Contains(lower, "access token")
}

func notReadyLike(lower string) bool {
	return strings.Contains(lower, "hot context not ready") ||
		strings.Contains(lower, "auth manager not captured") ||
		strings.Contains(lower, "not ready")
}

func modelNotAvailableLike(lower, code string) bool {
	if code == "model_not_available" || code == "model_catalog_unavailable" {
		return true
	}
	return strings.Contains(lower, "model_not_available") ||
		strings.Contains(lower, "is not available for this qoder account") ||
		strings.Contains(lower, "model_catalog_unavailable") ||
		strings.Contains(lower, "no accounts serve model")
}
