package policy

// Test-facing invent ring accessors.
//
// RecentInvent / ResetInvent stay exported so cross-package provider tests can
// assert LogInvent attributions under CLI2API_SHADOW_INVENT. They are not a
// production API: call LogInvent / DiffOutboundBodies from live paths, and use
// these only from *_test.go (or equivalent test helpers).
//
// Implementation lives in internal/core/policy; this file documents the facade.
