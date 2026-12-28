package custom

import (
	"encoding/json"
	"fmt"
)

// SpecCredentialFormat is the v2 write format (W12). Legacy custom-api-v1 remains readable.
const SpecCredentialFormat = "provider-spec-v1"

// SpecEnvelope wraps a legacy Credential with optional Spec fields for upgrade writes.
type SpecEnvelope struct {
	Legacy json.RawMessage `json:"legacy"` // original custom-api-v1 payload
	Spec   json.RawMessage `json:"spec,omitempty"`
}

// upgradeCredentialPayload converts a custom-api-v1 payload into provider-spec-v1
// while preserving the original bytes under "legacy". Unexported: production
// loads via LoadCredentialPayload; only tests exercise the upgrade write shape.
func upgradeCredentialPayload(legacyPayload []byte) ([]byte, error) {
	if len(legacyPayload) == 0 {
		return nil, fmt.Errorf("empty credential payload")
	}
	// Validate legacy shape.
	var cred Credential
	if err := json.Unmarshal(legacyPayload, &cred); err != nil {
		return nil, fmt.Errorf("decode custom-api-v1: %w", err)
	}
	env := SpecEnvelope{Legacy: append(json.RawMessage(nil), legacyPayload...)}
	return json.Marshal(env)
}

// LoadCredentialPayload reads either custom-api-v1 or provider-spec-v1.
func LoadCredentialPayload(format string, payload []byte) (Credential, error) {
	switch format {
	case "", CredentialFormat:
		var cred Credential
		if err := json.Unmarshal(payload, &cred); err != nil {
			return Credential{}, err
		}
		return cred, nil
	case SpecCredentialFormat:
		var env SpecEnvelope
		if err := json.Unmarshal(payload, &env); err != nil {
			return Credential{}, err
		}
		if len(env.Legacy) == 0 {
			return Credential{}, fmt.Errorf("provider-spec-v1 missing legacy")
		}
		var cred Credential
		if err := json.Unmarshal(env.Legacy, &cred); err != nil {
			return Credential{}, err
		}
		return cred, nil
	default:
		return Credential{}, fmt.Errorf("unsupported credential format %q", format)
	}
}
