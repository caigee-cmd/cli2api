package providers

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ParseRetryAfterHeader parses an upstream Retry-After header. It accepts both
// forms defined by RFC 9110: delay-seconds and an HTTP date. A non-positive or
// unparseable value yields zero.
func ParseRetryAfterHeader(raw string) time.Duration {
	text := strings.TrimSpace(raw)
	if text == "" {
		return 0
	}
	if seconds, err := strconv.ParseFloat(text, 64); err == nil {
		if seconds > 0 {
			return time.Duration(seconds * float64(time.Second))
		}
		return 0
	}
	if at, err := http.ParseTime(text); err == nil {
		if wait := time.Until(at); wait > 0 {
			return wait
		}
	}
	return 0
}
