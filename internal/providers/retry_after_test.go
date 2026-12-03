package providers

import (
	"net/http"
	"testing"
	"time"
)

func TestParseRetryAfterHeader(t *testing.T) {
	if got := ParseRetryAfterHeader("7"); got != 7*time.Second {
		t.Fatalf("seconds = %v", got)
	}
	future := time.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat)
	if got := ParseRetryAfterHeader(future); got < 20*time.Second || got > 31*time.Second {
		t.Fatalf("http date = %v", got)
	}
	if got := ParseRetryAfterHeader("not-a-delay"); got != 0 {
		t.Fatalf("invalid = %v", got)
	}
}
