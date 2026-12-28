package executor

import (
	"errors"
	"strings"
	"testing"
)

func TestExecutionErrorRedactsWrappedCredentials(t *testing.T) {
	err := NewExecutionError(Classified{Kind: KindUnavailable, Message: ""}, errors.New("dial failed Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig"))
	msg := err.Error()
	if strings.Contains(msg, "eyJhbGci") || strings.Contains(strings.ToLower(msg), "bearer eyj") {
		t.Fatalf("credential leaked in ExecutionError: %q", msg)
	}
}

func TestExecutionErrorPrefersClassifiedMessage(t *testing.T) {
	err := NewExecutionError(Classified{Kind: KindAuth, Message: "session dead"}, errors.New("Authorization: Bearer secret-token"))
	if got := err.Error(); got != "session dead" {
		t.Fatalf("Error() = %q, want classified message", got)
	}
}
