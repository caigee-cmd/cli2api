package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/control"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/secrets"
)

type exportTestRuntime struct{ store accounts.AccountStore }

func (r exportTestRuntime) StartAccount(context.Context, accounts.Account) error { return nil }
func (r exportTestRuntime) StopAccount(string) error                             { return nil }
func (r exportTestRuntime) RemoveAccount(string) error                           { return nil }
func (r exportTestRuntime) SyncAccount(context.Context, accounts.Account, accounts.Account) error {
	return nil
}
func (r exportTestRuntime) AccountView(context.Context, string) (accounts.AccountView, error) {
	return accounts.AccountView{}, nil
}
func (r exportTestRuntime) Accounts(context.Context) ([]accounts.AccountView, error) { return nil, nil }
func (r exportTestRuntime) RefreshAccount(context.Context, string, bool) error       { return nil }
func (r exportTestRuntime) RefreshAll(context.Context, bool) error                   { return nil }
func (r exportTestRuntime) CheckinAccount(context.Context, string) (accounts.Account, error) {
	return accounts.Account{}, nil
}
func (r exportTestRuntime) CheckinAll(context.Context, bool, bool) ([]accounts.CheckinAllResult, error) {
	return nil, nil
}
func (r exportTestRuntime) ClearCooldown(context.Context, string, string) error { return nil }
func (r exportTestRuntime) ClaimStudentCredit(context.Context, string) (providers.CheckinResult, error) {
	return providers.CheckinResult{}, nil
}
func (r exportTestRuntime) SyncOverage(context.Context, string, *bool) (accounts.AccountView, error) {
	return accounts.AccountView{}, nil
}
func (r exportTestRuntime) ReloadProxyURL(context.Context, string) error     { return nil }
func (r exportTestRuntime) ReplaceProxyAPIKey(context.Context, string) error { return nil }
func (r exportTestRuntime) WorkerAdmin(context.Context, providers.AdminRequest) (providers.AdminResponse, error) {
	return providers.AdminResponse{}, nil
}
func (r exportTestRuntime) Store() accounts.AccountStore { return r.store }

type exportTestStore struct {
	accounts.AccountStore
	account accounts.Account
	format  string
	payload []byte
}

func (s *exportTestStore) Get(_ context.Context, id string) (accounts.Account, error) {
	if id != s.account.ID {
		return accounts.Account{}, accounts.ErrAccountNotFound
	}
	return s.account, nil
}
func (s *exportTestStore) List(context.Context) ([]accounts.Account, error) {
	return []accounts.Account{s.account}, nil
}
func (s *exportTestStore) LoadCredentialPayload(context.Context, string) (string, []byte, error) {
	return s.format, s.payload, nil
}

func TestAccountExportHTTPNeverReturnsPlaintext(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	ring, err := secrets.New("export-test", key, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := &exportTestStore{
		account: accounts.Account{ID: "acc-old", Name: "Primary", Provider: "qoder", ProviderRegion: "global", AuthType: "pat"},
		format:  "qoder-pat-v1",
		payload: []byte(`{"pat":"super-secret-token"}`),
	}
	services := control.New(exportTestRuntime{store: store})
	services.Accounts.Exporter = control.CredentialExportCodec{Ring: ring}
	h := &Handler{Control: services}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/accounts/export", nil)
	h.HandleAccountBundleExport(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bundle export status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Pragma") != "no-cache" {
		t.Fatalf("missing no-store headers: %+v", rec.Header())
	}
	if strings.Contains(rec.Body.String(), "super-secret-token") {
		t.Fatalf("plaintext credential leaked in bundle response: %s", rec.Body.String())
	}
	var bundle control.AccountBundle
	if err := json.Unmarshal(rec.Body.Bytes(), &bundle); err != nil {
		t.Fatal(err)
	}
	if bundle.Count != 1 || bundle.Accounts[0].Credential == nil || !strings.HasPrefix(bundle.Accounts[0].Credential.Credential, "v2.") {
		t.Fatalf("unexpected encrypted bundle: %+v", bundle)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/accounts/acc-old/export", nil)
	h.HandleAccountByID(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("single export status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Pragma") != "no-cache" {
		t.Fatalf("missing no-store headers: %+v", rec.Header())
	}
	if strings.Contains(rec.Body.String(), "super-secret-token") {
		t.Fatalf("plaintext credential leaked in single export: %s", rec.Body.String())
	}
	var single map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &single); err != nil {
		t.Fatal(err)
	}
	if single["encrypted"] != true || !strings.HasPrefix(single["credential"].(string), "v2.") {
		t.Fatalf("unexpected single export payload: %+v", single)
	}
}
