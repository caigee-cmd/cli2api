package executor

import "testing"

// A bare 4xx (no provider hint keywords) must classify as a deterministic
// invalid request: no failover, no cooldown, and the upstream status is kept
// instead of being rewritten to a generic 5xx/availability error.
func TestClassifyBare4xxIsInvalidRequestWithoutFailover(t *testing.T) {
	for _, status := range []int{400, 404, 405, 413, 415, 422} {
		got := Classify(status, `{"error":{"message":"rejected"}}`, "", "", "")
		if got.Kind != KindInvalidRequest {
			t.Fatalf("status %d kind = %q, want %q", status, got.Kind, KindInvalidRequest)
		}
		if got.Status != status {
			t.Fatalf("status %d preserved as %d", status, got.Status)
		}
		if got.Failover {
			t.Fatalf("status %d must not fail over", status)
		}
		if got.Cooldown != 0 {
			t.Fatalf("status %d cooldown = %s, want 0", status, got.Cooldown)
		}
	}
}

// Auth, rate limit, timeout and conflict keep their retryable policy.
func TestClassifySpecial4xxKeepPolicy(t *testing.T) {
	cases := []struct {
		status   int
		kind     string
		failover bool
	}{
		{401, KindAuth, true},
		{403, KindAuth, true},
		{408, KindUnavailable, true},
		{409, KindUnavailable, true},
		{429, KindRateLimit, true},
	}
	for _, tc := range cases {
		got := Classify(tc.status, `{"error":{"message":"retry"}}`, "", "", "")
		if got.Kind != tc.kind || got.Failover != tc.failover {
			t.Fatalf("status %d => kind=%q failover=%v, want %q/%v", tc.status, got.Kind, got.Failover, tc.kind, tc.failover)
		}
	}
}
