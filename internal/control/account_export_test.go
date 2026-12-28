package control

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/secrets"
)

func testKeyring(t *testing.T) *secrets.Keyring {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	ring, err := secrets.New("export-test", key, nil)
	if err != nil {
		t.Fatal(err)
	}
	return ring
}

func TestExportBundleDefaultsToEncryptedCredentials(t *testing.T) {
	svc, _, store, _ := newTestServices()
	svc.Accounts.Exporter = CredentialExportCodec{Ring: testKeyring(t)}
	store.accounts["acc-old"] = accounts.Account{
		ID: "acc-old", Name: "Primary", Provider: "qoder", ProviderRegion: "global",
		AuthType: "pat", Enabled: true, MaxInFlight: 4, Priority: 60,
	}
	secret := `{"pat":"super-secret-token"}`
	store.payloads["acc-old"] = []byte(secret)
	store.payloadFormats["acc-old"] = "qoder-pat-v1"
	ctx := context.Background()

	bundle, err := svc.Accounts.ExportBundle(ctx)
	if err != nil {
		t.Fatalf("ExportBundle: %v", err)
	}
	if bundle.Count != 1 || len(bundle.Accounts) != 1 {
		t.Fatalf("unexpected bundle: %+v", bundle)
	}
	entry := bundle.Accounts[0]
	if entry.Credential == nil || entry.Credential.Format != "qoder-pat-v1" || !isEncryptedExportEnvelope(entry.Credential.Credential) {
		t.Fatalf("expected sealed export credential: %+v", entry.Credential)
	}
	raw, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "super-secret-token") {
		t.Fatalf("plaintext credential leaked in bundle: %s", raw)
	}
	decrypted, err := svc.Accounts.DecodeEncryptedExportCredential(entry.Credential.SourceAccountID, entry.Credential.Format, entry.Credential.Credential)
	if err != nil || string(decrypted) != secret {
		t.Fatalf("decoded=%s err=%v", decrypted, err)
	}
	var decoded AccountBundle
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	decoded.Accounts[0].Name = "Restored"
	decoded.Accounts[0].Enabled = false
	result, err := svc.Accounts.ImportBundle(ctx, decoded)
	if err != nil || result.Succeeded != 1 {
		t.Fatalf("ImportBundle: %+v err=%v", result, err)
	}
	imported := result.Data[0]
	if got := string(store.payloads[imported.ID]); got != secret {
		t.Fatalf("credential not restored: %s", got)
	}
	if store.payloadFormats[imported.ID] != "qoder-pat-v1" {
		t.Fatalf("credential format not restored: %s", store.payloadFormats[imported.ID])
	}
}

func TestExportBundleRejectsCrossAccountCiphertextReplay(t *testing.T) {
	svc, _, store, _ := newTestServices()
	svc.Accounts.Exporter = CredentialExportCodec{Ring: testKeyring(t)}
	store.accounts["acc-a"] = accounts.Account{ID: "acc-a", Name: "A", Provider: "qoder", ProviderRegion: "global"}
	store.accounts["acc-b"] = accounts.Account{ID: "acc-b", Name: "B", Provider: "qoder", ProviderRegion: "global"}
	store.payloadFormats["acc-a"] = "qoder-pat-v1"
	store.payloads["acc-a"] = []byte(`{"pat":"account-a-secret"}`)
	store.payloadFormats["acc-b"] = "qoder-pat-v1"
	store.payloads["acc-b"] = []byte(`{"pat":"account-b-secret"}`)

	bundle, err := svc.Accounts.ExportBundle(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Accounts) != 2 {
		t.Fatalf("accounts = %d", len(bundle.Accounts))
	}
	indexOf := func(name string) int {
		for i := range bundle.Accounts {
			if bundle.Accounts[i].Name == name {
				return i
			}
		}
		return -1
	}
	aIndex, bIndex := indexOf("A"), indexOf("B")
	if aIndex < 0 || bIndex < 0 {
		t.Fatalf("missing accounts: %+v", bundle.Accounts)
	}
	// Replace B's compact credential with A's ciphertext while keeping B's
	// source account identity. AAD must reject the substitution.
	bundle.Accounts[bIndex].Credential.Credential = bundle.Accounts[aIndex].Credential.Credential
	result, err := svc.Accounts.ImportBundle(context.Background(), bundle)
	if err == nil || result.Succeeded != 0 {
		t.Fatalf("cross-account ciphertext replay was not rejected: result=%+v err=%v", result, err)
	}
	for id, payload := range store.payloads {
		if id != "acc-a" && id != "acc-b" {
			t.Fatalf("rejected replay left account %s with payload %s", id, payload)
		}
	}
}

func TestExportBundleRejectsStolenSourceIdentityAndFormat(t *testing.T) {
	svc, _, store, _ := newTestServices()
	svc.Accounts.Exporter = CredentialExportCodec{Ring: testKeyring(t)}
	store.accounts["acc-a"] = accounts.Account{ID: "acc-a", Name: "A", Provider: "qoder", ProviderRegion: "global"}
	store.accounts["acc-b"] = accounts.Account{ID: "acc-b", Name: "B", Provider: "qoder", ProviderRegion: "global"}
	store.payloadFormats["acc-a"] = "qoder-pat-v1"
	store.payloads["acc-a"] = []byte(`{"pat":"account-a-secret"}`)
	store.payloadFormats["acc-b"] = "qoder-pat-v1"
	store.payloads["acc-b"] = []byte(`{"pat":"account-b-secret"}`)
	bundle, err := svc.Accounts.ExportBundle(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var aIndex, bIndex int = -1, -1
	for i := range bundle.Accounts {
		switch bundle.Accounts[i].Name {
		case "A":
			aIndex = i
		case "B":
			bIndex = i
		}
	}
	if aIndex < 0 || bIndex < 0 {
		t.Fatalf("missing accounts: %+v", bundle.Accounts)
	}
	bundle.Accounts[bIndex].Credential.SourceAccountID = bundle.Accounts[aIndex].Credential.SourceAccountID
	bundle.Accounts[bIndex].Credential.Credential = bundle.Accounts[aIndex].Credential.Credential
	result, err := svc.Accounts.ImportBundle(context.Background(), bundle)
	if err == nil || result.Succeeded != 0 {
		t.Fatalf("stolen source identity replay was not rejected: result=%+v err=%v", result, err)
	}
}

func TestExportBundleRejectsTamperedCredentialFormatAndBundleMAC(t *testing.T) {
	svc, _, store, _ := newTestServices()
	svc.Accounts.Exporter = CredentialExportCodec{Ring: testKeyring(t)}
	store.accounts["acc-a"] = accounts.Account{ID: "acc-a", Name: "A", Provider: "qoder", ProviderRegion: "global"}
	store.payloadFormats["acc-a"] = "qoder-pat-v1"
	store.payloads["acc-a"] = []byte(`{"pat":"account-a-secret"}`)
	ctx := context.Background()
	bundle, err := svc.Accounts.ExportBundle(ctx)
	if err != nil {
		t.Fatal(err)
	}

	tampered := bundle
	tampered.Accounts = append([]AccountBundleEntry(nil), bundle.Accounts...)
	tampered.Accounts[0] = bundle.Accounts[0]
	cred := *bundle.Accounts[0].Credential
	cred.Format = "other-format"
	tampered.Accounts[0].Credential = &cred
	result, err := svc.Accounts.ImportBundle(ctx, tampered)
	if result.Succeeded != 0 || err == nil {
		t.Fatalf("tampered format import succeeded: result=%+v err=%v", result, err)
	}
}

func TestExportFailsClosedWithoutKeyring(t *testing.T) {
	svc, _, store, _ := newTestServices()
	store.accounts["acc-old"] = accounts.Account{ID: "acc-old", Name: "Primary", Provider: "qoder", ProviderRegion: "global"}
	store.payloads["acc-old"] = []byte(`{"pat":"super-secret-token"}`)
	store.payloadFormats["acc-old"] = "qoder-pat-v1"
	ctx := context.Background()
	if _, err := svc.Accounts.Export(ctx, "acc-old"); err == nil {
		t.Fatal("Export without keyring must fail closed")
	}
	bundle, err := svc.Accounts.ExportBundle(ctx)
	if err != nil {
		t.Fatalf("ExportBundle should still export settings: %v", err)
	}
	if bundle.Accounts[0].Credential != nil {
		t.Fatalf("unexpected plaintext credential when no keyring configured: %+v", bundle.Accounts[0].Credential)
	}
}

func TestExportPlaintextRequiresExplicitOptIn(t *testing.T) {
	svc, _, store, _ := newTestServices()
	svc.Accounts.Exporter = CredentialExportCodec{Ring: testKeyring(t)}
	store.accounts["acc-old"] = accounts.Account{ID: "acc-old", Name: "Primary", Provider: "qoder", ProviderRegion: "global"}
	store.payloads["acc-old"] = []byte(`{"pat":"super-secret-token"}`)
	store.payloadFormats["acc-old"] = "qoder-pat-v1"
	exported, err := svc.Accounts.ExportPlaintext(context.Background(), "acc-old")
	if err != nil || exported.Credential != `{"pat":"super-secret-token"}` {
		t.Fatalf("explicit plaintext export=%+v err=%v", exported, err)
	}
}
