package control

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
)

// CredentialExporter seals portable account credential material for export.
// Export/ExportBundle never return plaintext provider credentials by default.
// The purpose string binds the exported envelope to its format and account
// identity so a ciphertext cannot be replayed against another account or
// interpretation.
type CredentialExporter interface {
	SealCredentialExport(purpose string, plaintext []byte) (string, error)
}

// CredentialExportCodec is injected by app when an external master keyring is
// available. It reuses the existing v2 AES-256-GCM keyring format.
type CredentialExportCodec struct {
	Ring interface {
		Seal(purpose string, plaintext []byte) (string, error)
		Open(purpose, ciphertext string) ([]byte, error)
	}
}

func (c CredentialExportCodec) SealCredentialExport(purpose string, plaintext []byte) (string, error) {
	if c.Ring == nil {
		return "", fmt.Errorf("credential export keyring unavailable")
	}
	return c.Ring.Seal(purpose, plaintext)
}
func (c CredentialExportCodec) OpenCredentialExport(purpose, ciphertext string) ([]byte, error) {
	if c.Ring == nil {
		return nil, fmt.Errorf("credential export keyring unavailable")
	}
	return c.Ring.Open(purpose, ciphertext)
}

const credentialExportPurpose = "credential-export:v2:"

// credentialExportPurposeFor binds an exported envelope to the source account
// and credential format. Length prefixes make account ids containing colons
// unambiguous, and the key version/id remains in the v2 envelope AAD. Import
// must open with the source id recorded beside the envelope; using the newly
// allocated target account id would make bundles non-portable, while omitting
// the source id would let a ciphertext be substituted between accounts.
func credentialExportPurposeFor(accountID, format string) string {
	accountID = strings.TrimSpace(accountID)
	format = strings.TrimSpace(format)
	return fmt.Sprintf("%s%d:%s:%d:%s", credentialExportPurpose, len(accountID), accountID, len(format), format)
}

func (a *Accounts) credentialExporter() CredentialExporter {
	if a == nil {
		return nil
	}
	return a.Exporter
}

func (a *Accounts) sealExportCredential(accountID, format string, plaintext []byte) (string, error) {
	exporter := a.credentialExporter()
	if exporter == nil {
		return "", operationError("credential_export_unavailable", "encrypted credential export requires a configured master keyring")
	}
	if len(plaintext) == 0 {
		return "", nil
	}
	return exporter.SealCredentialExport(credentialExportPurposeFor(accountID, format), plaintext)
}

// AccountExport carries the encrypted portable credential for one account.
// Credential is a sealed v2 envelope string, never plaintext JSON.
type AccountExport struct {
	// SourceAccountID is the identity authenticated by the exported envelope.
	// It is carried beside portable bundles so import can verify the source
	// binding before assigning the credential to a newly created account id.
	SourceAccountID string
	Format          string
	Name            string
	Provider        string
	Region          string
	Credential      string
	UserBlob        string
	MachineID       string
}

// Export returns an encrypted credential snapshot for one account. Use
// ExportPlaintext only for an explicit operator-approved plaintext export.
func (a *Accounts) Export(ctx context.Context, id string) (AccountExport, error) {
	return a.export(ctx, id, false)
}

// ExportPlaintext is an explicit, fail-closed opt-in for legacy plaintext
// credential export. It is never called by the default console handlers.
func (a *Accounts) ExportPlaintext(ctx context.Context, id string) (AccountExport, error) {
	return a.export(ctx, id, true)
}

func (a *Accounts) export(ctx context.Context, id string, plaintext bool) (AccountExport, error) {
	account, err := a.GetStored(ctx, id)
	if err != nil {
		return AccountExport{}, err
	}
	// PAT-backed Qoder accounts (qoder-pat-v1) store a portable credential
	// payload, not the legacy CLI blob; export them by payload so the bundle can
	// be re-imported. Other providers and legacy Qoder (qoder-native-v1) keep
	// their existing branches.
	var format string
	var payload []byte
	if account.Provider != "qoder" {
		format, payload, err = a.LoadCredentialPayload(ctx, id)
	} else if loadedFormat, loadedPayload, loadErr := a.LoadCredentialPayload(ctx, id); loadErr == nil && loadedFormat == "qoder-pat-v1" && len(loadedPayload) > 0 {
		format, payload = loadedFormat, loadedPayload
	} else {
		credential, nativeErr := a.LoadNativeCredential(ctx, id)
		if nativeErr != nil {
			return AccountExport{}, nativeErr
		}
		out := AccountExport{
			SourceAccountID: account.ID,
			Format:          "qoder-native-v1", Name: account.Name, Provider: account.Provider, Region: account.ProviderRegion,
			MachineID: credential.MachineID,
		}
		if plaintext {
			out.UserBlob = base64.StdEncoding.EncodeToString(credential.UserBlob)
		} else {
			sealed, sealErr := a.sealExportCredential(account.ID, out.Format, credential.UserBlob)
			if sealErr != nil {
				return AccountExport{}, sealErr
			}
			out.UserBlob = sealed
		}
		return out, nil
	}
	if err != nil {
		return AccountExport{}, err
	}
	out := AccountExport{
		SourceAccountID: account.ID,
		Format:          format, Name: account.Name, Provider: account.Provider, Region: account.ProviderRegion,
	}
	if plaintext {
		out.Credential = string(payload)
	} else {
		sealed, sealErr := a.sealExportCredential(account.ID, format, payload)
		if sealErr != nil {
			return AccountExport{}, sealErr
		}
		out.Credential = sealed
	}
	return out, nil
}

// DecodeEncryptedExportCredential extracts plaintext bytes from a sealed
// export envelope for the authenticated source account. It is used by
// explicit import paths; decryption always requires the source identity that
// was bound at export time.
func (a *Accounts) DecodeEncryptedExportCredential(accountID, format, envelope string) ([]byte, error) {
	decoder := a.credentialExporter()
	if decoder == nil {
		return nil, operationError("credential_export_unavailable", "encrypted credential import requires a configured master keyring")
	}
	opener, ok := decoder.(interface {
		OpenCredentialExport(purpose, ciphertext string) ([]byte, error)
	})
	if !ok {
		return nil, operationError("credential_export_unavailable", "credential exporter cannot open encrypted exports")
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil, operationError("invalid_export_credential", "encrypted credential export is missing its source account id")
	}
	return opener.OpenCredentialExport(credentialExportPurposeFor(accountID, format), envelope)
}

func isEncryptedExportEnvelope(value string) bool {
	return strings.HasPrefix(value, "v2.")
}
