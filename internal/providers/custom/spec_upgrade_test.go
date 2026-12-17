package custom

import (
	"encoding/json"
	"testing"
)

func TestUpgradeAndLoadCredentialPayload(t *testing.T) {
	legacy, _ := json.Marshal(Credential{
		Format: CredentialFormat, APIKey: "k", BaseURL: "https://example.com/v1", Protocol: ProtocolOpenAI,
		Models: []string{"m1"},
	})
	upgraded, err := upgradeCredentialPayload(legacy)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := LoadCredentialPayload(SpecCredentialFormat, upgraded)
	if err != nil {
		t.Fatal(err)
	}
	if cred.BaseURL != "https://example.com/v1" || cred.APIKey != "k" {
		t.Fatalf("cred=%+v", cred)
	}
	// Legacy format still loads.
	cred2, err := LoadCredentialPayload(CredentialFormat, legacy)
	if err != nil || cred2.APIKey != "k" {
		t.Fatalf("legacy load=%+v err=%v", cred2, err)
	}
}
