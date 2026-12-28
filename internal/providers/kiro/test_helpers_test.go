package kiro

// Test-only helpers kept beside the tests so they stay out of the production
// build: endpoint overrides for httptest servers and the TokenType label the
// account tests assert on outgoing requests.

func setTestHosts(base string) func() {
	hostMu.Lock()
	prevChat, prevRest := chatOverride, restOverride
	chatOverride, restOverride = base, base
	hostMu.Unlock()
	return func() {
		hostMu.Lock()
		chatOverride, restOverride = prevChat, prevRest
		hostMu.Unlock()
	}
}

func (c Credential) tokenType() string {
	switch {
	case c.isAPIKey():
		return "API_KEY"
	case c.isExternal():
		return "EXTERNAL_IDP"
	default:
		return ""
	}
}
