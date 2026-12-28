package providers

import (
	"strings"
	"testing"
)

func TestRedactUpstreamBodyStripsCredentialShapes(t *testing.T) {
	raw := `auth failed Authorization: Bearer sk-live-ABCDEFGHijklmnop and pat_ABCDEFGHijklmnop jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.signature`
	got := RedactUpstreamBody(raw, 0)
	for _, leak := range []string{"sk-live-ABCDEFGHijklmnop", "pat_ABCDEFGHijklmnop", "eyJhbGciOiJIUzI1NiJ9", "signature"} {
		if strings.Contains(got, leak) {
			t.Fatalf("leaked %q in %q", leak, got)
		}
	}
	if !strings.Contains(got, "Bearer [redacted]") {
		t.Fatalf("missing bearer redaction: %q", got)
	}
}

func TestRedactUpstreamBodyStripsBareHyphenatedKeys(t *testing.T) {
	raw := `invalid api key sk-proj-abc123456789 and sk-ant-api03-zzzzzzzz and user_abcdef123456`
	got := RedactUpstreamBody(raw, 0)
	for _, leak := range []string{"sk-proj-abc123456789", "sk-ant-api03-zzzzzzzz", "user_abcdef123456"} {
		if strings.Contains(got, leak) {
			t.Fatalf("leaked %q in %q", leak, got)
		}
	}
	if !strings.Contains(got, "sk-[redacted]") || !strings.Contains(got, "user_[redacted]") {
		t.Fatalf("missing key redaction: %q", got)
	}
}

func TestHTTPStatusErrorStringOmitsCredentialShapes(t *testing.T) {
	err := HTTPStatusError{Op: "catalog", Status: 401, Body: `{"error":"Bearer secret-token-value"}`}
	msg := err.Error()
	if strings.Contains(msg, "secret-token-value") {
		t.Fatalf("Error() leaked credential: %q", msg)
	}
	if !strings.Contains(msg, "Bearer [redacted]") {
		t.Fatalf("Error() missing redaction: %q", msg)
	}
}
