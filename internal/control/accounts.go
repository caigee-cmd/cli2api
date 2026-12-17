package control

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Runtime is the process lifecycle surface control calls. Persistence and
// enable/import order live here; Manager only starts, stops, and syncs the pool.
type Runtime interface {
	StartAccount(ctx context.Context, account accounts.Account) error
	StopAccount(id string) error
	RemoveAccount(id string) error
	SyncAccount(ctx context.Context, before, after accounts.Account) error
	AccountView(ctx context.Context, id string) (accounts.AccountView, error)
	Accounts(ctx context.Context) ([]accounts.AccountView, error)
	RefreshAccount(ctx context.Context, id string, forceQuota bool) error
	RefreshAll(ctx context.Context, forceQuota bool) error
	CheckinAccount(ctx context.Context, accountID string) (accounts.Account, error)
	CheckinAll(ctx context.Context, force, includeDisabled bool) ([]accounts.CheckinAllResult, error)
	// ClearCooldown drops the live cooldown for one account; an empty model
	// clears the account-wide cooldown and every model cooldown.
	ClearCooldown(ctx context.Context, accountID, model string) error
	ClaimStudentCredit(ctx context.Context, accountID string) (providers.CheckinResult, error)
	// SyncOverage reads the upstream overage switch when enabled is nil, and
	// sets it otherwise. The returned view includes the stored quota.
	SyncOverage(ctx context.Context, accountID string, enabled *bool) (accounts.AccountView, error)
	ReloadProxyURL(ctx context.Context, value string) error
	ReplaceProxyAPIKey(ctx context.Context, key string) error
	WorkerAdmin(ctx context.Context, input providers.AdminRequest) (providers.AdminResponse, error)
	Store() accounts.AccountStore
}

// Accounts orchestrates console account operations through Store + Runtime.
// HTTP handlers keep decoding and error-code mapping.
type Accounts struct {
	Providers *providers.Registry
	runtime   Runtime
}

func NewAccounts(runtime Runtime) *Accounts {
	if runtime == nil {
		return nil
	}
	return &Accounts{runtime: runtime}
}

func (a *Accounts) store() accounts.AccountStore {
	return a.runtime.Store()
}

func (a *Accounts) List(ctx context.Context, refresh bool) ([]accounts.AccountView, error) {
	if refresh {
		_ = a.runtime.RefreshAll(ctx, true)
	}
	return a.runtime.Accounts(ctx)
}

// Count returns the number of stored accounts without building console views.
func (a *Accounts) Count(ctx context.Context) (int, error) {
	return a.store().CountAccounts(ctx)
}

// ListLiveMeta returns thin account rows for /api/live without quota or routing.
func (a *Accounts) ListLiveMeta(ctx context.Context) ([]accounts.LiveAccountMeta, error) {
	return a.store().ListLiveMeta(ctx)
}

func (a *Accounts) Get(ctx context.Context, id string) (accounts.AccountView, error) {
	return a.runtime.AccountView(ctx, id)
}

func (a *Accounts) Create(ctx context.Context, input accounts.CreateAccount) (accounts.Account, error) {
	account, err := a.store().Create(ctx, input)
	if err != nil {
		return accounts.Account{}, err
	}
	if account.Enabled {
		if err := a.runtime.StartAccount(ctx, account); err != nil {
			return account, err
		}
	}
	return account, nil
}

func (a *Accounts) Update(ctx context.Context, id string, input accounts.UpdateAccount) (accounts.Account, error) {
	before, err := a.store().Get(ctx, id)
	if err != nil {
		return accounts.Account{}, err
	}
	if err := a.store().Update(ctx, id, input); err != nil {
		return accounts.Account{}, err
	}
	after, err := a.store().Get(ctx, id)
	if err != nil {
		return accounts.Account{}, err
	}
	if err := a.runtime.SyncAccount(ctx, before, after); err != nil {
		return after, err
	}
	return after, nil
}

func (a *Accounts) Delete(ctx context.Context, id string) error {
	if err := a.runtime.StopAccount(id); err != nil {
		return err
	}
	if err := a.store().Delete(ctx, id); err != nil {
		return err
	}
	return a.runtime.RemoveAccount(id)
}

func (a *Accounts) ImportNative(ctx context.Context, input accounts.ImportAccount) (accounts.Account, error) {
	account, err := a.store().Create(ctx, accounts.CreateAccount{
		AutoCheckin: input.AutoCheckin, CheckinTime: input.CheckinTime,
		Name: input.Name, Provider: input.Provider, Region: input.Region, Enabled: false,
		MaxInFlight: input.MaxInFlight, Priority: input.Priority, CreditFloor: input.CreditFloor, PercentFloor: input.PercentFloor, DropSystemPrompt: input.DropSystemPrompt, NoCooldown: input.NoCooldown,
		WorkBuddyAutoCheckin: input.WorkBuddyAutoCheckin, WorkBuddyCheckinTime: input.WorkBuddyCheckinTime, ProxyURL: input.ProxyURL,
	})
	if err != nil {
		return accounts.Account{}, err
	}
	if err := a.store().SaveCredential(ctx, account.ID, "native", input.Credential); err != nil {
		_ = a.store().Delete(ctx, account.ID)
		return accounts.Account{}, err
	}
	if input.Enabled {
		enabled := true
		if err := a.store().Update(ctx, account.ID, accounts.UpdateAccount{Enabled: &enabled}); err != nil {
			return accounts.Account{}, err
		}
		account, err = a.store().Get(ctx, account.ID)
		if err != nil {
			return accounts.Account{}, err
		}
		if err := a.runtime.StartAccount(ctx, account); err != nil {
			return account, err
		}
	}
	return a.store().Get(ctx, account.ID)
}

// ImportCredentialPayload creates a disabled in-process account, writes the
// provider credential blob, then optionally enables it. Credential write
// failure deletes the account, matching the previous HTTP handler. A Get
// after a successful write is best-effort, also matching that handler.
func (a *Accounts) ImportCredentialPayload(ctx context.Context, input accounts.CreateAccount, format string, payload []byte, enable bool) (accounts.Account, error) {
	input.Enabled = false
	account, err := a.store().Create(ctx, input)
	if err != nil {
		return accounts.Account{}, err
	}
	if err := a.store().SaveCredentialPayload(ctx, account.ID, format, payload); err != nil {
		_ = a.store().Delete(ctx, account.ID)
		_ = a.runtime.RemoveAccount(account.ID)
		return accounts.Account{}, err
	}
	if enable {
		enabled := true
		if err := a.store().Update(ctx, account.ID, accounts.UpdateAccount{Enabled: &enabled}); err != nil {
			return accounts.Account{}, err
		}
		account, err = a.store().Get(ctx, account.ID)
		if err != nil {
			return accounts.Account{}, err
		}
		if err := a.runtime.StartAccount(ctx, account); err != nil {
			return account, err
		}
	}
	imported, _ := a.store().Get(ctx, account.ID)
	return imported, nil
}

func (a *Accounts) RefreshAll(ctx context.Context, forceQuota bool) error {
	return a.runtime.RefreshAll(ctx, forceQuota)
}

func (a *Accounts) RefreshAccount(ctx context.Context, id string, forceQuota bool) error {
	return a.runtime.RefreshAccount(ctx, id, forceQuota)
}

func (a *Accounts) GetStored(ctx context.Context, id string) (accounts.Account, error) {
	return a.store().Get(ctx, id)
}

func (a *Accounts) ListCheckins(ctx context.Context, id string, limit int) ([]accounts.CheckinRecord, error) {
	return a.store().ListCheckinRecords(ctx, id, limit)
}

func (a *Accounts) Checkin(ctx context.Context, id string) (accounts.Account, error) {
	account, err := a.GetStored(ctx, id)
	if err != nil {
		return accounts.Account{}, err
	}
	if _, supported := providers.CheckinFor(account.Provider, account.ProviderRegion); !supported {
		return accounts.Account{}, operationError("provider_unsupported", "check-in is not available for this provider and region")
	}
	return a.runtime.CheckinAccount(ctx, id)
}

// ClearCooldown resets the account's cooldown (and, with an empty model, every
// model cooldown) so the next request can try it again, then returns the
// refreshed view.
func (a *Accounts) ClearCooldown(ctx context.Context, id, model string) (accounts.AccountView, error) {
	if _, err := a.GetStored(ctx, id); err != nil {
		return accounts.AccountView{}, err
	}
	if err := a.runtime.ClearCooldown(ctx, id, model); err != nil {
		return accounts.AccountView{}, operationError("account_not_running", err.Error())
	}
	return a.runtime.AccountView(ctx, id)
}

func (a *Accounts) CheckinAll(ctx context.Context, force, includeDisabled bool) ([]accounts.CheckinAllResult, error) {
	results, err := a.runtime.CheckinAll(ctx, force, includeDisabled)
	if err != nil {
		return nil, operationError("checkin_all_failed", err.Error())
	}
	return results, nil
}

func (a *Accounts) SyncOverage(ctx context.Context, id string, enabled *bool) (accounts.AccountView, error) {
	if a == nil || a.runtime == nil {
		return accounts.AccountView{}, operationError("not_ready", "account service unavailable")
	}
	return a.runtime.SyncOverage(ctx, id, enabled)
}

func (a *Accounts) ClaimStudentCredit(ctx context.Context, id string) (providers.CheckinResult, error) {
	account, err := a.GetStored(ctx, id)
	if err != nil {
		return providers.CheckinResult{}, err
	}
	if account.Provider != "codearts" {
		return providers.CheckinResult{}, operationError("provider_unsupported", "student-credit claim is only available for CodeArts")
	}
	return a.runtime.ClaimStudentCredit(ctx, id)
}

func (a *Accounts) LoadCredentialPayload(ctx context.Context, id string) (string, []byte, error) {
	return a.store().LoadCredentialPayload(ctx, id)
}

func (a *Accounts) LoadNativeCredential(ctx context.Context, id string) (accounts.NativeCredential, error) {
	return a.store().LoadCredential(ctx, id)
}

func (a *Accounts) ReloadProxyURL(ctx context.Context, value string) error {
	return a.runtime.ReloadProxyURL(ctx, value)
}

func (a *Accounts) ReplaceProxyAPIKey(ctx context.Context, key string) error {
	return a.runtime.ReplaceProxyAPIKey(ctx, key)
}

type AccountExport struct {
	Format     string
	Name       string
	Provider   string
	Region     string
	Credential []byte
	UserBlob   string
	MachineID  string
}

func (a *Accounts) Export(ctx context.Context, id string) (AccountExport, error) {
	account, err := a.GetStored(ctx, id)
	if err != nil {
		return AccountExport{}, err
	}
	// PAT-backed Qoder accounts (qoder-pat-v1) store a portable credential
	// payload, not the legacy CLI blob; export them by payload so the bundle can
	// be re-imported. Other providers and legacy Qoder (qoder-native-v1) keep
	// their existing branches.
	if account.Provider != "qoder" {
		format, payload, err := a.LoadCredentialPayload(ctx, id)
		if err != nil {
			return AccountExport{}, err
		}
		return AccountExport{
			Format: format, Name: account.Name, Provider: account.Provider, Region: account.ProviderRegion, Credential: payload,
		}, nil
	}
	if format, payload, err := a.LoadCredentialPayload(ctx, id); err == nil && format == "qoder-pat-v1" && len(payload) > 0 {
		return AccountExport{
			Format: format, Name: account.Name, Provider: account.Provider, Region: account.ProviderRegion, Credential: payload,
		}, nil
	}
	credential, err := a.LoadNativeCredential(ctx, id)
	if err != nil {
		return AccountExport{}, err
	}
	return AccountExport{
		Format: "qoder-native-v1", Name: account.Name, Provider: account.Provider, Region: account.ProviderRegion,
		UserBlob: base64.StdEncoding.EncodeToString(credential.UserBlob), MachineID: credential.MachineID,
	}, nil
}

type AccountAdminAction struct {
	AccountID     string
	Action        string
	Method        string
	ContentType   string
	Body          []byte
	CallbackURL   string
	LoginMethod   string
	LoginStartURL string
}

type AccountAdminResult struct {
	Kind        string
	Session     providers.LoginSession
	LoginDone   bool
	LoginStatus string
	LoginMsg    string
	Worker      providers.AdminResponse
}

func (a *Accounts) Admin(ctx context.Context, input AccountAdminAction) (AccountAdminResult, error) {
	account, storeErr := a.GetStored(ctx, input.AccountID)
	inProcess := storeErr == nil && account.Provider != "" && account.Provider != "qoder"
	switch input.Action {
	case "checkins", "checkin":
		if storeErr != nil {
			return AccountAdminResult{}, storeErr
		}
		if _, supported := providers.CheckinFor(account.Provider, account.ProviderRegion); !supported {
			return AccountAdminResult{}, operationError("provider_unsupported", "check-in is not available for this provider and region")
		}
		return AccountAdminResult{Kind: input.Action}, nil
	case "login/device":
		if inProcess {
			if err := a.prepareLogin(ctx, account, input.LoginMethod, input.LoginStartURL); err != nil {
				return AccountAdminResult{}, err
			}
			session, err := a.StartLogin(ctx, input.AccountID)
			if err != nil {
				return AccountAdminResult{}, err
			}
			return AccountAdminResult{Kind: "login_start", Session: session, LoginStatus: "pending"}, nil
		}
		return a.workerAdmin(ctx, input)
	case "login/status":
		if inProcess {
			done, message, err := a.PollLogin(ctx, input.AccountID)
			if err != nil {
				return AccountAdminResult{}, err
			}
			status := "pending"
			if done {
				status = "ok"
			}
			return AccountAdminResult{Kind: "login_status", LoginDone: done, LoginStatus: status, LoginMsg: message}, nil
		}
		return a.workerAdmin(ctx, input)
	case "login/callback":
		if !inProcess {
			return AccountAdminResult{}, operationError("not_found", "unknown account action")
		}
		if err := a.CompleteLogin(ctx, input.AccountID, input.CallbackURL); err != nil {
			return AccountAdminResult{}, err
		}
		return AccountAdminResult{Kind: "login_complete", LoginStatus: "ok", LoginMsg: "login complete"}, nil
	case "login/pat":
		if storeErr != nil {
			return AccountAdminResult{}, storeErr
		}
		// Qoder PAT login now stores the PAT as qoder-pat-v1 (in-process
		// Bridge path) instead of forwarding to the worker. Legacy Qoder
		// accounts that lack a CredentialImporter still fall through to the
		// workerAdmin path; this mirrors the old behavior for them.
		var payload struct {
			PAT string `json:"pat"`
		}
		if err := json.Unmarshal(input.Body, &payload); err != nil {
			return AccountAdminResult{}, operationError("invalid_request", err.Error())
		}
		if err := a.LoginPAT(ctx, input.AccountID, payload.PAT); err != nil {
			// Fall back to the worker path only when the provider genuinely has
			// no PAT importer (legacy Qoder blob accounts). Any other error —
			// invalid_credential, credential_save_failed, a store failure — is a
			// real login failure and must be returned as-is; forwarding it to the
			// worker would swallow the cause and send the PAT to the daemon.
			var opErr *OperationError
			if errors.As(err, &opErr) && opErr.Code == "provider_unsupported" {
				return a.workerAdmin(ctx, input)
			}
			return AccountAdminResult{}, err
		}
		return AccountAdminResult{Kind: "login_complete", LoginStatus: "ok", LoginMsg: "login complete"}, nil
	case "rewarm":
		if inProcess {
			return AccountAdminResult{}, operationError("not_found", "unknown account action")
		}
		return a.workerAdmin(ctx, input)
	default:
		return AccountAdminResult{}, operationError("not_found", "unknown account action")
	}
}

func (a *Accounts) workerAdmin(ctx context.Context, input AccountAdminAction) (AccountAdminResult, error) {
	worker, err := a.runtime.WorkerAdmin(ctx, providers.AdminRequest{
		AccountID: input.AccountID, Action: input.Action, Method: input.Method, ContentType: input.ContentType, Body: input.Body,
	})
	if err != nil {
		return AccountAdminResult{}, err
	}
	return AccountAdminResult{Kind: "worker", Worker: worker}, nil
}
