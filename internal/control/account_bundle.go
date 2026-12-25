package control

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

const (
	// AccountBundleFormat identifies a full console account migration file.
	AccountBundleFormat = "cli2api-accounts"
	// AccountBundleVersion is bumped when the JSON shape changes incompatibly.
	AccountBundleVersion = 1
)

// AccountBundleCredential is the portable credential material for one account.
// Native Qoder accounts carry user_blob/machine_id; all other providers carry
// an already-normalized credential payload.
type AccountBundleCredential struct {
	// SourceAccountID is the original account whose identity is authenticated
	// by an encrypted export envelope. It is intentionally separate from the
	// newly allocated import account id.
	SourceAccountID string `json:"source_account_id,omitempty"`
	Format          string `json:"format"`
	Credential      string `json:"credential,omitempty"`
	UserBlob        string `json:"user_blob,omitempty"`
	MachineID       string `json:"machine_id,omitempty"`
}

// AccountBundleEntry is one account plus its settings and credential.
type AccountBundleEntry struct {
	Name                 string                   `json:"name"`
	Provider             string                   `json:"provider"`
	Region               string                   `json:"region"`
	AuthType             string                   `json:"auth_type,omitempty"`
	Enabled              bool                     `json:"enabled"`
	MaxInFlight          int                      `json:"max_inflight"`
	Priority             int                      `json:"priority"`
	NoCooldown           bool                     `json:"no_cooldown,omitempty"`
	EnabledModels        []string                 `json:"enabled_models,omitempty"`
	ModelsRestricted     bool                     `json:"models_restricted,omitempty"`
	AutoCheckin          bool                     `json:"auto_checkin,omitempty"`
	CheckinTime          string                   `json:"checkin_time,omitempty"`
	WorkBuddyAutoCheckin bool                     `json:"workbuddy_auto_checkin,omitempty"`
	WorkBuddyCheckinTime string                   `json:"workbuddy_checkin_time,omitempty"`
	ProxyURL             string                   `json:"proxy_url,omitempty"`
	Credential           *AccountBundleCredential `json:"credential,omitempty"`
}

// AccountBundle is the full export/import file. Accounts without a stored
// credential are still exported so their routing settings survive migration.
type AccountBundle struct {
	Format     string               `json:"format"`
	Version    int                  `json:"version"`
	ExportedAt string               `json:"exported_at"`
	Count      int                  `json:"count"`
	Accounts   []AccountBundleEntry `json:"accounts"`
	// Integrity authenticates the credential-bearing metadata of an encrypted
	// bundle with the external master keyring. Routing/display fields such as
	// Name, Enabled, or ProxyURL are intentionally excluded so an operator can
	// adjust them before import, while swapping a credential, format, source
	// account id, or provider/region between entries is rejected as a whole.
	Integrity string `json:"integrity,omitempty"`
}

type bundleIntegrityItem struct {
	SourceAccountID string `json:"source_account_id"`
	Provider        string `json:"provider"`
	Region          string `json:"region"`
	Format          string `json:"format"`
	Credential      string `json:"credential,omitempty"`
	UserBlob        string `json:"user_blob,omitempty"`
	MachineID       string `json:"machine_id,omitempty"`
}

const bundleIntegrityPurpose = "credential-export-bundle-integrity:v1"

func (b AccountBundle) canonicalIntegrityPayload() ([]byte, error) {
	items := make([]bundleIntegrityItem, len(b.Accounts))
	for i, entry := range b.Accounts {
		item := bundleIntegrityItem{
			Provider: strings.TrimSpace(entry.Provider),
			Region:   strings.TrimSpace(entry.Region),
		}
		if entry.Credential != nil {
			item.SourceAccountID = strings.TrimSpace(entry.Credential.SourceAccountID)
			item.Format = strings.TrimSpace(entry.Credential.Format)
			item.Credential = entry.Credential.Credential
			item.UserBlob = entry.Credential.UserBlob
			item.MachineID = entry.Credential.MachineID
		}
		items[i] = item
	}
	return json.Marshal(struct {
		Format   string                `json:"format"`
		Version  int                   `json:"version"`
		Accounts []bundleIntegrityItem `json:"accounts"`
	}{Format: strings.TrimSpace(b.Format), Version: b.Version, Accounts: items})
}

func bundleHasEncryptedCredential(bundle AccountBundle) bool {
	for _, entry := range bundle.Accounts {
		if entry.Credential == nil {
			continue
		}
		if isEncryptedExportEnvelope(entry.Credential.Credential) || isEncryptedExportEnvelope(entry.Credential.UserBlob) {
			return true
		}
	}
	return false
}

func (a *Accounts) sealBundleIntegrity(bundle AccountBundle) (string, error) {
	payload, err := bundle.canonicalIntegrityPayload()
	if err != nil {
		return "", err
	}
	// Seal the canonical manifest under a dedicated purpose. Import opens it
	// and compares the exact canonical bytes with the supplied bundle.
	exporter := a.credentialExporter()
	if exporter == nil {
		return "", operationError("credential_export_unavailable", "bundle integrity requires a configured master keyring")
	}
	return exporter.SealCredentialExport(bundleIntegrityPurpose, payload)
}

func (a *Accounts) verifyBundleIntegrity(bundle AccountBundle) error {
	if !bundleHasEncryptedCredential(bundle) {
		return nil
	}
	decoder := a.credentialExporter()
	if decoder == nil {
		return operationError("credential_export_unavailable", "encrypted bundle integrity verification requires a configured master keyring")
	}
	opener, ok := decoder.(interface {
		OpenCredentialExport(purpose, ciphertext string) ([]byte, error)
	})
	if !ok {
		return operationError("credential_export_unavailable", "credential exporter cannot verify bundle integrity")
	}
	if strings.TrimSpace(bundle.Integrity) == "" {
		return operationError("invalid_bundle_integrity", "encrypted account bundle is missing its integrity tag")
	}
	expectedPayload, err := bundle.canonicalIntegrityPayload()
	if err != nil {
		return operationError("invalid_bundle_integrity", "bundle integrity payload cannot be encoded")
	}
	authenticatedPayload, err := opener.OpenCredentialExport(bundleIntegrityPurpose, bundle.Integrity)
	if err != nil {
		return operationError("invalid_bundle_integrity", "account bundle integrity verification failed")
	}
	if len(authenticatedPayload) != len(expectedPayload) || subtle.ConstantTimeCompare(authenticatedPayload, expectedPayload) != 1 {
		return operationError("invalid_bundle_integrity", "account bundle credential metadata was modified after export")
	}
	return nil
}

// ExportBundle builds a portable migration file from every stored account.
func (a *Accounts) ExportBundle(ctx context.Context) (AccountBundle, error) {
	stored, err := a.store().List(ctx)
	if err != nil {
		return AccountBundle{}, err
	}
	bundle := AccountBundle{
		Format:     AccountBundleFormat,
		Version:    AccountBundleVersion,
		ExportedAt: time.Now().UTC().Format(time.RFC3339),
		Accounts:   make([]AccountBundleEntry, 0, len(stored)),
	}
	for _, account := range stored {
		entry := AccountBundleEntry{
			Name:                 account.Name,
			Provider:             account.Provider,
			Region:               account.ProviderRegion,
			AuthType:             account.AuthType,
			Enabled:              account.Enabled,
			MaxInFlight:          account.MaxInFlight,
			Priority:             account.Priority,
			NoCooldown:           account.NoCooldown,
			EnabledModels:        account.EnabledModels,
			ModelsRestricted:     account.ModelsRestricted,
			AutoCheckin:          account.AutoCheckin,
			CheckinTime:          account.CheckinTime,
			WorkBuddyAutoCheckin: account.WorkBuddyAutoCheckin,
			WorkBuddyCheckinTime: account.WorkBuddyCheckinTime,
			// Export the saved override only. The effective proxy may be the
			// provider policy, and writing that back would pin every account.
			ProxyURL: account.StoredProxyURL,
		}
		// A missing credential is not fatal: keep the account configuration so
		// the operator can sign in again after the move.
		if exported, exportErr := a.Export(ctx, account.ID); exportErr == nil {
			credential := &AccountBundleCredential{
				SourceAccountID: exported.SourceAccountID,
				Format:          exported.Format,
			}
			if exported.Format == "qoder-native-v1" {
				credential.UserBlob = exported.UserBlob
				if isEncryptedExportEnvelope(credential.UserBlob) {
					credential.Format = exported.Format
				}
				credential.MachineID = exported.MachineID
			} else {
				credential.Credential = exported.Credential
			}
			entry.Credential = credential
		}
		bundle.Accounts = append(bundle.Accounts, entry)
	}
	bundle.Count = len(bundle.Accounts)
	if bundleHasEncryptedCredential(bundle) {
		tag, tagErr := a.sealBundleIntegrity(bundle)
		if tagErr != nil {
			return AccountBundle{}, tagErr
		}
		bundle.Integrity = tag
	}
	return bundle, nil
}

// ImportBundle restores every account in a migration file. Import is additive:
// existing accounts and IDs are never touched; new accounts get fresh IDs.
// Failure policy matches ImportAll: valid entries are kept, failures reported.
func (a *Accounts) ImportBundle(ctx context.Context, bundle AccountBundle) (AccountImportResult, error) {
	if !strings.EqualFold(strings.TrimSpace(bundle.Format), AccountBundleFormat) {
		return AccountImportResult{}, operationError("unsupported_format", "unsupported account bundle format")
	}
	if bundle.Version > AccountBundleVersion {
		return AccountImportResult{}, operationError("unsupported_format", fmt.Sprintf("unsupported account bundle version %d", bundle.Version))
	}
	if err := a.verifyBundleIntegrity(bundle); err != nil {
		return AccountImportResult{}, err
	}
	result := AccountImportResult{Object: "import_result", Data: make([]accounts.Account, 0, len(bundle.Accounts))}
	for i, entry := range bundle.Accounts {
		account, err := a.importBundleEntry(ctx, entry)
		if err != nil {
			result.Failed++
			result.Errors = append(result.Errors, AccountImportItemError{
				Index: i, Name: entry.Name, Message: err.Error(),
			})
			continue
		}
		result.Succeeded++
		result.Data = append(result.Data, account)
	}
	if result.Succeeded == 0 {
		msg := "account bundle import failed"
		if len(result.Errors) > 0 {
			msg = result.Errors[0].Message
		}
		return result, operationError("account_import_failed", msg)
	}
	return result, nil
}

func (a *Accounts) importBundleEntry(ctx context.Context, entry AccountBundleEntry) (accounts.Account, error) {
	create := accounts.CreateAccount{
		Name:                 strings.TrimSpace(entry.Name),
		Provider:             strings.TrimSpace(entry.Provider),
		Region:               strings.TrimSpace(entry.Region),
		Enabled:              false,
		MaxInFlight:          entry.MaxInFlight,
		Priority:             entry.Priority,
		NoCooldown:           boolPtr(entry.NoCooldown),
		WorkBuddyAutoCheckin: boolPtr(entry.WorkBuddyAutoCheckin),
		WorkBuddyCheckinTime: entry.WorkBuddyCheckinTime,
		AutoCheckin:          boolPtr(entry.AutoCheckin),
		CheckinTime:          entry.CheckinTime,
		ProxyURL:             entry.ProxyURL,
	}
	account, err := a.store().Create(ctx, create)
	if err != nil {
		return accounts.Account{}, err
	}
	cleanup := func() {
		_ = a.store().Delete(ctx, account.ID)
		_ = a.runtime.RemoveAccount(account.ID)
	}
	if credential := entry.Credential; credential != nil {
		if credential.Format == "qoder-native-v1" {
			blob, err := base64.StdEncoding.DecodeString(credential.UserBlob)
			if err != nil {
				if !isEncryptedExportEnvelope(credential.UserBlob) {
					cleanup()
					return accounts.Account{}, fmt.Errorf("user_blob must be base64: %w", err)
				}
			}
			userBlob := blob
			if isEncryptedExportEnvelope(credential.UserBlob) {
				decoded, decodeErr := a.DecodeEncryptedExportCredential(credential.SourceAccountID, credential.Format, credential.UserBlob)
				if decodeErr != nil {
					cleanup()
					return accounts.Account{}, decodeErr
				}
				userBlob = decoded
			}
			if err := a.store().SaveCredential(ctx, account.ID, "native", accounts.NativeCredential{
				UserBlob: userBlob, MachineID: credential.MachineID,
			}); err != nil {
				cleanup()
				return accounts.Account{}, err
			}
		} else if strings.TrimSpace(credential.Credential) != "" {
			payload := []byte(credential.Credential)
			if isEncryptedExportEnvelope(credential.Credential) {
				decoded, decodeErr := a.DecodeEncryptedExportCredential(credential.SourceAccountID, credential.Format, credential.Credential)
				if decodeErr != nil {
					cleanup()
					return accounts.Account{}, decodeErr
				}
				payload = decoded
			}
			if err := a.store().SaveCredentialPayload(ctx, account.ID, credential.Format, payload); err != nil {
				cleanup()
				return accounts.Account{}, err
			}
			if authType := strings.TrimSpace(entry.AuthType); authType != "" && authType != "none" {
				_ = a.store().SetCredentialAuthType(ctx, account.ID, authType)
			}
		}
	}
	// Apply the final enabled state. Store.Update ignores bundle routing when a
	// provider policy exists, and restores it for unpolicied providers.
	enabled := entry.Enabled
	update := accounts.UpdateAccount{
		Enabled:         &enabled,
		EnabledModels:   entry.EnabledModels,
		SetModelRouting: true,
	}
	if err := a.store().Update(ctx, account.ID, update); err != nil {
		cleanup()
		return accounts.Account{}, err
	}
	account, err = a.store().Get(ctx, account.ID)
	if err != nil {
		return accounts.Account{}, err
	}
	if enabled {
		if err := a.runtime.StartAccount(ctx, account); err != nil {
			return account, err
		}
	}
	return a.store().Get(ctx, account.ID)
}

func boolPtr(value bool) *bool {
	return &value
}
