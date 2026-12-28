package providers

import (
	"regexp"
	"strings"
)

var (
	bearerSnippetPattern = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._\-+/=]{8,}`)
	skSnippetPattern     = regexp.MustCompile(`(?i)\bsk-[A-Za-z0-9_-]{8,}`)
	patSnippetPattern    = regexp.MustCompile(`(?i)\bpat_[A-Za-z0-9_-]{8,}`)
	userSnippetPattern   = regexp.MustCompile(`(?i)\buser_[A-Za-z0-9._-]{8,}`)
	jwtSnippetPattern    = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b`)
)

// RedactUpstreamBody strips common credential shapes from upstream error
// snippets before they land in host logs. Truncates to maxBytes when > 0.
func RedactUpstreamBody(body string, maxBytes int) string {
	safe := strings.TrimSpace(body)
	if safe == "" {
		return ""
	}
	safe = bearerSnippetPattern.ReplaceAllString(safe, "Bearer [redacted]")
	safe = skSnippetPattern.ReplaceAllString(safe, "sk-[redacted]")
	safe = patSnippetPattern.ReplaceAllString(safe, "pat_[redacted]")
	safe = userSnippetPattern.ReplaceAllString(safe, "user_[redacted]")
	safe = jwtSnippetPattern.ReplaceAllString(safe, "[redacted-jwt]")
	if maxBytes > 0 && len(safe) > maxBytes {
		safe = safe[:maxBytes]
	}
	return safe
}
