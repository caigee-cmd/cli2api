package policy

// Test-facing invent ring accessors.
//
// RecentInvent / ResetInvent stay exported so cross-package provider tests can
// assert LogInvent attributions under CLI2API_SHADOW_INVENT. They are not a
// production API: call LogInvent / DiffOutboundBodies from live paths, and use
// these only from *_test.go (or equivalent test helpers).
//
// A separate invent_testutil package or //go:build gate would force -tags or
// call-site churn across providers; keeping a documented export is intentional.

// RecentInvent returns a copy of the invent ring for tests.
func RecentInvent() []InventEvent {
	mu.Lock()
	defer mu.Unlock()
	out := make([]InventEvent, len(recent))
	copy(out, recent)
	return out
}

// ResetInvent clears the invent ring for tests.
func ResetInvent() {
	mu.Lock()
	recent = nil
	mu.Unlock()
}
