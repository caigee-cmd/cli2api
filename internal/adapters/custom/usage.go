package custom

import (
	legacy "github.com/caigee-cmd/cli2api/internal/providers/custom"
)

// Re-export Custom API usage-query types so console/control do not import
// providers/custom directly (adapters-only entry for provider-specific ops).

const (
	ProviderID       = legacy.ProviderID
	CredentialFormat = legacy.CredentialFormat
)

type (
	Credential      = legacy.Credential
	UsageQueryInput = legacy.UsageQueryInput
	UsageQueryView  = legacy.UsageQueryView
)

func DecodeCredential(payload []byte) (legacy.Credential, error) {
	return legacy.DecodeCredential(payload)
}
