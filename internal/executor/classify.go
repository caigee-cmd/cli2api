package executor

import (
	"encoding/json"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

const maxRetryAfter = accounts.MaxRateLimitCooldown
const minRateLimitCooldown = 30 * time.Second
const maxQuotaRetryAfter = 24 * time.Hour
const maxWorkBuddyResetCooldown = 24 * time.Hour

// Test seams: cooldown jitter and Retry-After parsing are deterministic when
// tests install fixed clock/random sources.
var (
	retryAfterNow       = time.Now
	cooldownJitterInt63 = rand.Int63n
)

type Classified struct {
	Kind       string
	Status     int
	Failover   bool
	Cooldown   time.Duration
	Code       string
	Type       string
	Message    string
	RetryAfter time.Duration
	// Model scopes the cooldown to one public model. When set, only that
	// model is cooled; the account keeps serving everything else.
	Model string
	// Source is accounts.CooldownSourceUpstream or CooldownSourceGateway.
	// Empty means upstream (provider-originated).
	Source string
	// Hard marks an upstream-provided reset/rate-limit decision that is
	// authoritative, rather than soft-open capacity noise. The pool writes
	// the model cooldown on the first failure instead of probing it twice.
	Hard bool
}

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

// applyCooldownJitter spreads ±12.5% around a cooldown so shared upstream
// outages do not wake every personal account in the same tick.
func applyCooldownJitter(d time.Duration) time.Duration {
	if d <= time.Second {
		return d
	}
	span := d / 8
	if span <= 0 {
		return d
	}
	return d - span + time.Duration(cooldownJitterInt63(int64(2*span)+1))
}

func ParseRetryAfterHint(body, header string, fallback time.Duration) time.Duration {
	return clampRetryAfter(parseRetryAfterHintValue(body, header, fallback, retryAfterNow()))
}

func parseRetryAfterHintValue(body, header string, fallback time.Duration, now time.Time) time.Duration {
	if parsed := parseRetryAfterValue(header, now); parsed > 0 {
		return parsed
	}
	if parsed := retryAfterFromBody(body, now); parsed > 0 {
		return parsed
	}
	return fallback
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

func clampWorkBuddyReset(value time.Duration) time.Duration {
	if value <= 0 {
		return 0
	}
	if value > maxWorkBuddyResetCooldown {
		return maxWorkBuddyResetCooldown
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
	catalogUnavailable := strings.Contains(lower, "model_catalog_unavailable") ||
		strings.Contains(lower, "dynamic model catalog is unavailable") ||
		strings.Contains(lower, "model catalog unavailable")
	if kind == "" {
		typeHint := kindHintFromErrorType(code, typ)
		switch {
		case quotaLike(lower, code, typ):
			kind = KindQuota
		case modelNotAvailableLike(lower, code):
			kind = KindModelNotAvailable
		case notReadyLike(lower):
			kind = KindNotReady
		case status == 499:
			kind = KindCanceled
		case IsInvalidRequestText(lower) || typeHint == KindInvalidRequest:
			kind = KindInvalidRequest
		case (authLike(lower) && !quotaLike(lower, code, typ) && !rateLike(lower)) || typeHint == KindAuth:
			kind = KindAuth
		case rateLike(lower) || typeHint == KindRateLimit || code == "429" || status == 429:
			kind = KindRateLimit
		case status == 401 || status == 403:
			kind = KindAuth
		case status >= 400 && status < 500 &&
			status != 401 && status != 403 && status != 408 && status != 409 && status != 429:
			// A bare 4xx other than auth/rate/timeout/conflict means the
			// request shape or content is wrong. Retrying another account or
			// cooling this one down would misreport provider health and may
			// trip shared failover for a deterministic client error.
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
	if kind == KindInvalidRequest && modelNotAvailableLike(lower, code) {
		// Some adapters initially label every HTTP 400 as invalid_request. A
		// model-scoped "not available" answer is retryable on another member of
		// a cross-provider aggregation, so it must escape that generic bucket.
		kind = KindModelNotAvailable
	}

	out := Classified{
		Kind: kind, Message: strings.TrimSpace(msg), Code: firstNonEmpty(code, kind), Type: firstNonEmpty(typ, "api_error"),
		// HTTP/body classification is an upstream answer by default.
		Source: CooldownSourceUpstream,
	}
	switch kind {
	case KindQuota:
		out.Status = 429
		// Quota is per account: another account in the pool can still serve
		// the request, so cool this one down and let the executor fail over.
		// When every account is exhausted the route itself stops with
		// insufficient_quota (see quotaBlockedMessage / coolingPickError).
		out.Failover = true
		if hint := parseRetryAfterHintValue(body, retryAfter, 0, retryAfterNow()); hint > 0 {
			if hint > maxQuotaRetryAfter {
				hint = maxQuotaRetryAfter
			}
			out.Cooldown = hint
		} else {
			out.Cooldown = NextLocalMidnightCooldown()
		}
		out.Code = firstNonEmpty(code, "insufficient_quota")
		out.Type = "insufficient_quota"
	case KindCanceled:
		out.Status = 499
		out.Failover = false
		out.Cooldown = 0
		out.Code = firstNonEmpty(code, "request_canceled")
		out.Type = firstNonEmpty(typ, "api_error")
		out.Source = CooldownSourceGateway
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
			out.RetryAfter = ParseRetryAfterHint(body, retryAfter, 0)
			break
		}
		out.Failover = true
		explicitHint := parseRetryAfterHintValue(body, retryAfter, 0, retryAfterNow())
		if explicitHint > 0 {
			// A provider-supplied Retry-After/reset is authoritative. Mark it
			// hard so the pool does not spend a second request crossing the
			// soft-open allowance before writing the cooldown.
			out.Hard = true
			out.Cooldown = clampRetryAfter(explicitHint)
		} else {
			out.Cooldown = 60 * time.Second
		}
		if out.Cooldown > 0 && out.Cooldown < minRateLimitCooldown {
			out.Cooldown = minRateLimitCooldown
		}
	case KindAuth:
		if status == 401 {
			out.Status = 401
		} else {
			out.Status = 403
		}
		out.Failover = true
		out.Cooldown = ParseRetryAfterHint(body, retryAfter, 30*time.Second)
		out.Code = firstNonEmpty(code, "unauthorized")
	case KindNotReady:
		out.Status = 503
		out.Failover = true
		out.Cooldown = ParseRetryAfterHint(body, retryAfter, 10*time.Second)
		out.Code = firstNonEmpty(code, "not_ready")
		// Worker/context readiness is a local gate, not an upstream cool-down.
		out.Source = CooldownSourceGateway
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
		out.Cooldown = ParseRetryAfterHint(body, retryAfter, 15*time.Second)
		out.Code = firstNonEmpty(code, "upstream_error")
	}
	if failoverHint == "0" {
		out.Failover = false
	} else if failoverHint == "1" {
		out.Failover = true
	}
	if code != providers.CodeUpstreamQueued {
		out.RetryAfter = out.Cooldown
	}
	if out.Message == "" {
		out.Message = out.Code
	}
	return out
}

func extractError(body string) (msg, code, typ, kind string) {
	text := strings.TrimSpace(body)
	if text == "" {
		return "", "", "", ""
	}
	var parsed map[string]any
	if json.Unmarshal([]byte(text), &parsed) == nil {
		if errObj, ok := parsed["error"].(map[string]any); ok {
			return extractErrorObject(errObj)
		}
		// OpenAI Responses terminal failures wrap the error under
		// response.error ({"type":"response.failed","response":{"error":{...}}}).
		// Parse the nested object so status/kind/cooldown classification and
		// the client-facing message/code match an equivalent HTTP error body.
		if response, ok := parsed["response"].(map[string]any); ok {
			if errObj, ok := response["error"].(map[string]any); ok {
				if msg, code, typ, kind := extractErrorObject(errObj); msg != "" || code != "" || typ != "" || kind != "" {
					return msg, code, typ, kind
				}
			}
		}
		if m, ok := parsed["message"].(string); ok {
			msg = m
		} else if m, ok := parsed["msg"].(string); ok {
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

func kindHintFromErrorType(code, typ string) string {
	for _, raw := range []string{code, typ} {
		value := strings.ToLower(strings.TrimSpace(raw))
		switch {
		case value == "":
		case strings.Contains(value, "invalid_request"), strings.Contains(value, "bad_request"), value == "validation_error":
			return KindInvalidRequest
		case strings.Contains(value, "rate_limit"), strings.Contains(value, "too_many_requests"):
			return KindRateLimit
		case strings.Contains(value, "authentication"), strings.Contains(value, "permission"), strings.Contains(value, "unauthorized"):
			return KindAuth
		}
	}
	return ""
}

func extractErrorObject(errObj map[string]any) (msg, code, typ, kind string) {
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
		strings.Contains(lower, "exceeded the quota") ||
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
	if strings.Contains(lower, "null pointer") ||
		strings.Contains(lower, "forbidden") ||
		strings.Contains(lower, "duplicate request") ||
		strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "credential") ||
		strings.Contains(lower, "refresh token") ||
		strings.Contains(lower, "access token") {
		return true
	}
	// Match status codes as tokens, not digit substrings inside request ids
	// or hex blobs ("req401abc" must not cool the account as auth).
	return hasAuthStatusToken(lower, "401") || hasAuthStatusToken(lower, "403")
}

func hasAuthStatusToken(lower, code string) bool {
	for idx := 0; idx < len(lower); {
		i := strings.Index(lower[idx:], code)
		if i < 0 {
			return false
		}
		i += idx
		beforeOK := i == 0 || !isAlnumByte(lower[i-1])
		after := i + len(code)
		afterOK := after >= len(lower) || !isAlnumByte(lower[after])
		if beforeOK && afterOK {
			return true
		}
		idx = i + 1
	}
	return false
}

func isAlnumByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func notReadyLike(lower string) bool {
	return strings.Contains(lower, "hot context not ready") ||
		strings.Contains(lower, "auth manager not captured") ||
		strings.Contains(lower, "not ready")
}

func modelNotAvailableLike(lower, code string) bool {
	if code == "model_not_available" || code == "model_not_found" || code == "model_catalog_unavailable" || code == "11102" {
		return true
	}
	return strings.Contains(lower, "model_not_available") ||
		strings.Contains(lower, "model_not_found") ||
		strings.Contains(lower, "model not found") ||
		strings.Contains(lower, "is not available for this qoder account") ||
		strings.Contains(lower, "model_catalog_unavailable") ||
		strings.Contains(lower, "no accounts serve model") ||
		strings.Contains(lower, "service info not found") ||
		strings.Contains(lower, "model unavailable. please switch models") ||
		strings.Contains(lower, "当前模型不可用，请切换模型")
}
