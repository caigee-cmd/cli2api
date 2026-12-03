package executor

import (
	"net/http"
	"regexp"
	"strings"
)

var sensitivePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)bearer\s+[a-z0-9._~+/=-]{8,}`),
	regexp.MustCompile(`(?i)(api[_-]?key|token|secret|password|authorization)\s*[:=]\s*[^\s,;]{6,}`),
	regexp.MustCompile(`(?i)sk-[a-z0-9_-]{12,}`),
	regexp.MustCompile(`(?i)gh[pousr]_[a-z0-9]{20,}`),
	regexp.MustCompile(`(?i)xox[baprs]-[a-z0-9-]{10,}`),
	regexp.MustCompile(`(?i)https?://[^\s]*[?&](token|key|secret|sig)=[^\s&]+`),
	regexp.MustCompile(`[A-Za-z0-9+/]{40,}={0,2}`),
}

// PublicErrorMessage returns the only text a client may see for a classified
// failure. Provider and transport failures use a stable generic sentence so an
// upstream body cannot smuggle credentials, URLs, account identifiers, or
// prompt fragments into an HTTP error or an SSE failure frame. Client-side
// validation errors keep their detail after redaction.
func PublicErrorMessage(classified Classified) string {
	if classified.PublicMessage != "" {
		return classified.PublicMessage
	}
	switch classified.Source {
	case "provider_http", "provider_sse", "adapter", "worker", "transport":
		return genericUpstreamMessage(classified)
	}
	message := strings.TrimSpace(RedactSensitive(classified.Message))
	if message == "" {
		message = strings.TrimSpace(classified.Code)
	}
	if message == "" {
		message = "request failed"
	}
	return message
}

func genericUpstreamMessage(classified Classified) string {
	switch classified.Kind {
	case "quota":
		return "upstream quota exhausted"
	case "rate_limit":
		if classified.Code == "upstream_queued" {
			return "upstream queue is full; retry later"
		}
		return "upstream rate limit exceeded"
	case "auth":
		return "upstream authentication failed"
	case "invalid_request":
		return "upstream rejected the request"
	case "model_not_available":
		return "model is not available for this account"
	case "not_ready":
		return "upstream is not ready"
	case "canceled":
		return "request canceled"
	}
	switch {
	case classified.Status == http.StatusGatewayTimeout:
		return "upstream timed out"
	case classified.Status == http.StatusTooManyRequests:
		return "upstream rate limit exceeded"
	case classified.Status >= 500 || classified.Status == 0:
		return "upstream service error"
	default:
		return "upstream request failed"
	}
}

// RedactSensitive removes common credential shapes from a message that is
// safe to show a client. It is deliberately conservative for upstream bodies:
// those use genericUpstreamMessage instead of relying on pattern matching.
func RedactSensitive(message string) string {
	for _, pattern := range sensitivePatterns {
		message = pattern.ReplaceAllString(message, "[redacted]")
	}
	return message
}
