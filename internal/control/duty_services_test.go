package control

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

type stubImporter struct {
	format   string
	payload  []byte
	ready    bool
	err      error
	split    [][]byte
	splitErr error
}

func (s stubImporter) Validate([]byte) error { return nil }
func (s stubImporter) Format() string        { return s.format }
func (s stubImporter) PrepareImport(raw []byte) (providers.CredentialImport, error) {
	if s.err != nil {
		return providers.CredentialImport{}, s.err
	}
	payload := s.payload
	if len(payload) == 0 {
		payload = raw
	}
	return providers.CredentialImport{Payload: payload, Ready: s.ready}, nil
}
func (s stubImporter) SplitImport(raw []byte) ([][]byte, error) {
	if s.splitErr != nil {
		return nil, s.splitErr
	}
	if s.split != nil {
		return s.split, nil
	}
	return [][]byte{raw}, nil
}

type stubPrepareFailImporter struct {
	format string
	split  [][]byte
}

func (s *stubPrepareFailImporter) Validate([]byte) error { return nil }
func (s *stubPrepareFailImporter) Format() string        { return s.format }
func (s *stubPrepareFailImporter) SplitImport([]byte) ([][]byte, error) {
	return s.split, nil
}
func (s *stubPrepareFailImporter) PrepareImport(raw []byte) (providers.CredentialImport, error) {
	var probe struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(raw, &probe)
	if probe.AccessToken == "" {
		return providers.CredentialImport{}, fmt.Errorf("workbuddy credential requires access_token")
	}
	return providers.CredentialImport{Payload: raw, Ready: true}, nil
}

type stubLogin struct {
	session   providers.LoginSession
	startErr  error
	pollDone  bool
	pollMsg   string
	pollErr   error
	callback  string
	complete  error
	started   int
	polled    int
	completed int
}

func (s *stubLogin) StartLogin(context.Context, string) (providers.LoginSession, error) {
	s.started++
	return s.session, s.startErr
}
func (s *stubLogin) PollLogin(context.Context, string) (bool, string, error) {
	s.polled++
	return s.pollDone, s.pollMsg, s.pollErr
}
func (s *stubLogin) CompleteLogin(_ context.Context, _, callbackURL string) error {
	s.completed++
	s.callback = callbackURL
	return s.complete
}

func TestAccountsImportDispatchesCredentialImporter(t *testing.T) {
	svc, _, store, log := newTestServices()
	svc.Accounts.Providers = providers.NewRegistry()
	svc.Accounts.Providers.Register(providers.Adapter{
		ID:         "workbuddy",
		Credential: stubImporter{format: "workbuddy-oauth-v1", payload: []byte(`{"uid":"u1"}`), ready: true},
	})
	account, err := svc.Accounts.Import(context.Background(), AccountImportInput{
		Format: "workbuddy-oauth-v1", Name: "WB", Enabled: true,
	}, []byte(`{"access_token":"tok"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !account.Enabled || store.payloadFormats["acc-1"] != "workbuddy-oauth-v1" {
		t.Fatalf("account=%+v format=%q", account, store.payloadFormats["acc-1"])
	}
	if got := log.names; !equalCalls(got, []string{
		"store.Create", "store.SaveCredentialPayload", "store.Update", "store.Get", "runtime.StartAccount", "store.Get",
	}) {
		t.Fatalf("calls=%v", got)
	}
}

func TestAccountsImportAcceptsWorkbuddyAccountsAlias(t *testing.T) {
	svc, _, store, _ := newTestServices()
	svc.Accounts.Providers = providers.NewRegistry()
	svc.Accounts.Providers.Register(providers.Adapter{
		ID: "workbuddy",
		Credential: stubImporter{
			format:  "workbuddy-oauth-v1",
			payload: []byte(`{"access_token":"at","uid":"u1","nickname":"One"}`),
			ready:   true,
		},
	})
	account, err := svc.Accounts.Import(context.Background(), AccountImportInput{
		Format: "workbuddy-accounts", Name: "WB", Enabled: true,
	}, []byte(`{"format":"workbuddy-accounts","accounts":[{"uid":"u1","accessToken":"at"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if store.payloadFormats[account.ID] != "workbuddy-oauth-v1" {
		t.Fatalf("stored format=%q", store.payloadFormats[account.ID])
	}
}

func TestAccountsImportAllPartialSuccess(t *testing.T) {
	svc, _, store, _ := newTestServices()
	svc.Accounts.Providers = providers.NewRegistry()
	svc.Accounts.Providers.Register(providers.Adapter{
		ID: "workbuddy",
		Credential: stubImporter{
			format: "workbuddy-oauth-v1",
			ready:  true,
			split: [][]byte{
				[]byte(`{"access_token":"at1","uid":"u1","nickname":"One"}`),
				[]byte(`{"access_token":"at2","uid":"u2","nickname":"Two"}`),
			},
		},
	})
	result, err := svc.Accounts.ImportAll(context.Background(), AccountImportInput{
		Format: "workbuddy-accounts", Name: "Pool", Enabled: true,
	}, []byte(`{"format":"workbuddy-accounts"}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.Succeeded != 2 || result.Failed != 0 || len(result.Data) != 2 {
		t.Fatalf("result=%+v", result)
	}
	if len(store.accounts) != 2 {
		t.Fatalf("accounts=%d", len(store.accounts))
	}
	for _, account := range result.Data {
		if store.payloadFormats[account.ID] != "workbuddy-oauth-v1" {
			t.Fatalf("format for %s=%q", account.ID, store.payloadFormats[account.ID])
		}
	}
}

func TestAccountsImportAllSkipsBadEntries(t *testing.T) {
	svc, _, store, _ := newTestServices()
	svc.Accounts.Providers = providers.NewRegistry()
	svc.Accounts.Providers.Register(providers.Adapter{
		ID: "workbuddy",
		Credential: &stubPrepareFailImporter{
			format: "workbuddy-oauth-v1",
			split: [][]byte{
				[]byte(`{"access_token":"at1","uid":"u1","nickname":"One"}`),
				[]byte(`{"uid":"u2"}`),
			},
		},
	})
	result, err := svc.Accounts.ImportAll(context.Background(), AccountImportInput{
		Format: "workbuddy-accounts", Enabled: true,
	}, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.Succeeded != 1 || result.Failed != 1 || len(result.Errors) != 1 {
		t.Fatalf("result=%+v", result)
	}
	if len(store.accounts) != 1 {
		t.Fatalf("accounts=%d", len(store.accounts))
	}
}

func TestAccountsImportAllReportsSplitError(t *testing.T) {
	svc, _, _, _ := newTestServices()
	svc.Accounts.Providers = providers.NewRegistry()
	svc.Accounts.Providers.Register(providers.Adapter{
		ID: "workbuddy",
		Credential: stubImporter{
			format:   "workbuddy-oauth-v1",
			splitErr: fmt.Errorf("workbuddy-accounts package has no accounts"),
		},
	})
	_, err := svc.Accounts.ImportAll(context.Background(), AccountImportInput{
		Format: "workbuddy-accounts", Enabled: true,
	}, []byte(`{}`))
	var op *OperationError
	if !errors.As(err, &op) || op.Code != "invalid_credential" {
		t.Fatalf("err=%v", err)
	}
}

func TestAccountsImportRejectsUnknownFormat(t *testing.T) {
	svc, _, _, _ := newTestServices()
	svc.Accounts.Providers = providers.NewRegistry()
	_, err := svc.Accounts.Import(context.Background(), AccountImportInput{Format: "nope"}, nil)
	var op *OperationError
	if !errors.As(err, &op) || op.Code != "unsupported_format" {
		t.Fatalf("err=%v", err)
	}
}

func TestAccountsImportNativeRejectsBadBlob(t *testing.T) {
	svc, _, store, _ := newTestServices()
	_, err := svc.Accounts.Import(context.Background(), AccountImportInput{
		Format: "qoder-native-v1", UserBlob: "%%%",
	}, nil)
	var op *OperationError
	if !errors.As(err, &op) || op.Code != "invalid_user_blob" {
		t.Fatalf("err=%v", err)
	}
	if len(store.accounts) != 0 {
		t.Fatalf("leftover=%+v", store.accounts)
	}
}

func TestAccountsImportNativeUsesRuntime(t *testing.T) {
	svc, _, store, log := newTestServices()
	account, err := svc.Accounts.Import(context.Background(), AccountImportInput{
		Format: "qoder-native-v1", Name: "Q", UserBlob: base64.StdEncoding.EncodeToString([]byte("blob")), MachineID: "m1",
	}, nil)
	if err != nil || account.ID != "acc-1" {
		t.Fatalf("account=%+v err=%v", account, err)
	}
	if _, ok := store.accounts["acc-1"]; !ok {
		t.Fatal("native import did not persist")
	}
	if got := log.names; !equalCalls(got, []string{"store.Create", "store.SaveCredential", "store.Get"}) {
		t.Fatalf("calls=%v", got)
	}
}

func TestAccountsLoginOrchestratesAdapterWithoutHTTP(t *testing.T) {
	svc, _, store, _ := newTestServices()
	store.accounts["acc-1"] = accounts.Account{ID: "acc-1", Provider: "trae"}
	login := &stubLogin{session: providers.LoginSession{AuthURL: "https://auth.example/start"}, pollDone: true, pollMsg: "ok"}
	svc.Accounts.Providers = providers.NewRegistry()
	svc.Accounts.Providers.Register(providers.Adapter{ID: "trae", Login: login})

	session, err := svc.Accounts.StartLogin(context.Background(), "acc-1")
	if err != nil || session.AuthURL != "https://auth.example/start" {
		t.Fatalf("session=%+v err=%v", session, err)
	}
	done, message, err := svc.Accounts.PollLogin(context.Background(), "acc-1")
	if err != nil || !done || message != "ok" {
		t.Fatalf("poll done=%v msg=%q err=%v", done, message, err)
	}
	if err := svc.Accounts.CompleteLogin(context.Background(), "acc-1", "http://127.0.0.1/callback"); err != nil {
		t.Fatal(err)
	}
	if login.started != 1 || login.polled != 1 || login.completed != 1 || login.callback != "http://127.0.0.1/callback" {
		t.Fatalf("login=%+v", login)
	}
}

func TestAccountsAdminDispatchesInProcessLoginWithoutWorkerPath(t *testing.T) {
	svc, runtime, store, log := newTestServices()
	store.accounts["acc-1"] = accounts.Account{ID: "acc-1", Provider: "trae"}
	login := &stubLogin{session: providers.LoginSession{AuthURL: "https://auth.example/start"}}
	svc.Accounts.Providers = providers.NewRegistry()
	svc.Accounts.Providers.Register(providers.Adapter{ID: "trae", Login: login})

	result, err := svc.Accounts.Admin(context.Background(), AccountAdminAction{
		AccountID: "acc-1", Action: "login/device", Method: "POST",
	})
	if err != nil || result.Kind != "login_start" || result.Session.AuthURL != "https://auth.example/start" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if login.started != 1 {
		t.Fatalf("login=%+v", login)
	}
	for _, name := range log.names {
		if name == "runtime.WorkerAdmin" {
			t.Fatalf("in-process login must not hit worker admin: %v", log.names)
		}
	}
	_ = runtime
}

func TestAccountsAdminStoresCodexLoginMethod(t *testing.T) {
	svc, _, store, _ := newTestServices()
	store.accounts["acc-1"] = accounts.Account{ID: "acc-1", Provider: "codex"}
	login := &stubLogin{session: providers.LoginSession{AuthURL: "https://auth.openai.com/api/accounts/authorize"}}
	svc.Accounts.Providers = providers.NewRegistry()
	svc.Accounts.Providers.Register(providers.Adapter{ID: "codex", Login: login})

	result, err := svc.Accounts.Admin(context.Background(), AccountAdminAction{
		AccountID: "acc-1", Action: "login/device", Method: "POST", LoginMethod: "chatgpt",
	})
	if err != nil || result.Kind != "login_start" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if store.secrets["codex_login_method:acc-1"] != "chatgpt" {
		t.Fatalf("login method secret=%q", store.secrets["codex_login_method:acc-1"])
	}
	if _, err := svc.Accounts.Admin(context.Background(), AccountAdminAction{
		AccountID: "acc-1", Action: "login/device", Method: "POST", LoginMethod: "web",
	}); err == nil {
		t.Fatal("expected invalid login method")
	}
}

func TestAccountsAdminForwardsQoderLoginToWorker(t *testing.T) {
	svc, runtime, store, log := newTestServices()
	store.accounts["acc-1"] = accounts.Account{ID: "acc-1", Provider: "qoder"}
	result, err := svc.Accounts.Admin(context.Background(), AccountAdminAction{
		AccountID: "acc-1", Action: "login/device", Method: "POST",
	})
	if err != nil || result.Kind != "worker" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if runtime.adminReq.Action != "login/device" || runtime.adminReq.Method != "POST" {
		t.Fatalf("control must pass the action name, not a worker path: %+v", runtime.adminReq)
	}
	if got := log.names; !equalCalls(got, []string{"store.Get", "runtime.WorkerAdmin"}) {
		t.Fatalf("calls=%v", got)
	}
}

func TestAccountsCompleteLoginRequiresCompleter(t *testing.T) {
	svc, _, store, _ := newTestServices()
	store.accounts["acc-1"] = accounts.Account{ID: "acc-1", Provider: "workbuddy"}
	svc.Accounts.Providers = providers.NewRegistry()
	svc.Accounts.Providers.Register(providers.Adapter{ID: "workbuddy", Login: pollOnlyLogin{}})
	err := svc.Accounts.CompleteLogin(context.Background(), "acc-1", "http://127.0.0.1/callback")
	var op *OperationError
	if !errors.As(err, &op) || op.Code != "provider_unsupported" {
		t.Fatalf("err=%v", err)
	}
}

type pollOnlyLogin struct{}

func (pollOnlyLogin) StartLogin(context.Context, string) (providers.LoginSession, error) {
	return providers.LoginSession{}, nil
}
func (pollOnlyLogin) PollLogin(context.Context, string) (bool, string, error) {
	return false, "", nil
}

func TestKeyRotationPersistsPublishesAndReloads(t *testing.T) {
	svc, runtime, store, log := newTestServices()
	var published string
	rot := &KeyRotation{
		Keys: svc.Keys, Accounts: svc.Accounts, Mu: &sync.Mutex{},
		Generate: func() (string, error) { return "new-secret", nil },
		Publish:  func(secret string) { published = secret },
	}
	secret, err := rot.Rotate(context.Background())
	if err != nil || secret != "new-secret" || published != "new-secret" {
		t.Fatalf("secret=%q published=%q err=%v", secret, published, err)
	}
	if store.secrets["proxy_api_key"] != "new-secret" || runtime.proxyAPIKey != "new-secret" {
		t.Fatalf("store=%q runtime=%q", store.secrets["proxy_api_key"], runtime.proxyAPIKey)
	}
	if got := log.names; !equalCalls(got, []string{"store.GetSecret", "runtime.ReplaceProxyAPIKey", "store.SetSecret"}) {
		t.Fatalf("calls=%v", got)
	}
}

// A worker reload failure must not persist the new secret: otherwise the
// browser keeps the old key while SQLite and the verifier already moved on.
func TestKeyRotationLeavesStoreUntouchedWhenReloadFails(t *testing.T) {
	svc, runtime, store, _ := newTestServices()
	store.secrets["proxy_api_key"] = "old-secret"
	runtime.proxyAPIKey = "old-secret"
	runtime.replaceErr = errors.New("worker restart failed")
	var published string
	rot := &KeyRotation{
		Keys: svc.Keys, Accounts: svc.Accounts, Mu: &sync.Mutex{},
		Generate: func() (string, error) { return "new-secret", nil },
		Publish:  func(secret string) { published = secret },
	}
	if _, err := rot.Rotate(context.Background()); err == nil {
		t.Fatal("expected reload error")
	}
	if store.secrets["proxy_api_key"] != "old-secret" || published != "" {
		t.Fatalf("store=%q published=%q", store.secrets["proxy_api_key"], published)
	}
}

func TestKeyRotationSerializesConcurrentRotates(t *testing.T) {
	svc, _, _, _ := newTestServices()
	started := make(chan struct{})
	release := make(chan struct{})
	var n atomic.Int32
	rot := &KeyRotation{
		Keys: svc.Keys, Accounts: svc.Accounts, Mu: &sync.Mutex{},
		Generate: func() (string, error) {
			seq := n.Add(1)
			if seq == 1 {
				close(started)
				<-release
			}
			return fmt.Sprintf("secret-%d", seq), nil
		},
		Publish: func(string) {},
	}
	first := make(chan string, 1)
	second := make(chan string, 1)
	go func() {
		secret, err := rot.Rotate(context.Background())
		if err != nil {
			t.Error(err)
		}
		first <- secret
	}()
	<-started
	go func() {
		secret, err := rot.Rotate(context.Background())
		if err != nil {
			t.Error(err)
		}
		second <- secret
	}()
	time.Sleep(20 * time.Millisecond)
	select {
	case got := <-second:
		t.Fatalf("second rotate finished before lock released: %s", got)
	default:
	}
	close(release)
	if got := <-first; got != "secret-1" {
		t.Fatalf("first=%s", got)
	}
	if got := <-second; got != "secret-2" {
		t.Fatalf("second=%s", got)
	}
}

func TestSystemPatchPersistsAndAppliesRuntime(t *testing.T) {
	svc, runtime, store, _ := newTestServices()
	pool := executor.NewPool(nil, nil)
	var cross atomic.Bool
	sys := &System{
		Settings: svc.Settings, Accounts: svc.Accounts, Pool: pool,
		CrossProviderPool: &cross, Mu: &sync.Mutex{},
	}
	enabled := true
	strategy := accounts.RoutingStrategyFillFirst
	proxyURL := "http://127.0.0.1:8888"
	if err := sys.Patch(context.Background(), SystemSettingsPatch{
		CrossProviderModelPool: &enabled,
		RoutingStrategy:        &strategy,
		ProxyURL:               &proxyURL,
	}); err != nil {
		t.Fatal(err)
	}
	if !cross.Load() || pool.RoutingStrategy() != accounts.RoutingStrategyFillFirst {
		t.Fatalf("cross=%v strategy=%s", cross.Load(), pool.RoutingStrategy())
	}
	if store.secrets["proxy_url"] != proxyURL || runtime.proxyURL != proxyURL {
		t.Fatalf("proxy store=%q runtime=%q", store.secrets["proxy_url"], runtime.proxyURL)
	}
	current := sys.Current(context.Background())
	if current.RoutingStrategy != accounts.RoutingStrategyFillFirst || !current.CrossProviderModelPool {
		t.Fatalf("current=%+v", current)
	}
}

func TestSystemPatchPersistsDisabledAccountCheckinSetting(t *testing.T) {
	svc, _, store, _ := newTestServices()
	pool := executor.NewPool(nil, nil)
	var cross atomic.Bool
	sys := &System{
		Settings: svc.Settings, Accounts: svc.Accounts, Pool: pool,
		CrossProviderPool: &cross, Mu: &sync.Mutex{},
	}
	enabled := true
	if err := sys.Patch(context.Background(), SystemSettingsPatch{CheckinDisabledAccounts: &enabled}); err != nil {
		t.Fatal(err)
	}
	if store.secrets[checkinDisabledAccountsSecret] != "1" {
		t.Fatalf("stored setting=%q", store.secrets[checkinDisabledAccountsSecret])
	}
	if !sys.Current(context.Background()).CheckinDisabledAccounts {
		t.Fatal("current setting is disabled")
	}
}

// A PAT login that fails for a real reason (invalid credential, save failure)
// must surface that error instead of falling through to the worker path. Only
// provider_unsupported means "this provider has no PAT importer, try the legacy
// worker".
func TestAccountsAdminLoginPATDoesNotSwallowRealErrors(t *testing.T) {
	cases := []struct {
		name    string
		adapter providers.Adapter
		want    string
	}{
		{
			name: "invalid credential",
			adapter: providers.Adapter{ID: "qoder", Credential: stubImporter{
				format: "qoder-pat-v1",
				err:    errors.New("bad token"),
			}},
			want: "invalid_credential",
		},
		{
			name: "save failure",
			adapter: providers.Adapter{ID: "qoder", Credential: stubImporter{
				format: "qoder-pat-v1", payload: []byte(`{"pat":"x"}`),
			}},
			// store.payloadErr forces SaveCredentialPayload to fail.
			want: "credential_save_failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, store, log := newTestServices()
			store.accounts["acc-1"] = accounts.Account{ID: "acc-1", Provider: "qoder"}
			if tc.name == "save failure" {
				store.payloadErr = errors.New("disk full")
			}
			svc.Accounts.Providers = providers.NewRegistry()
			svc.Accounts.Providers.Register(tc.adapter)

			_, err := svc.Accounts.Admin(context.Background(), AccountAdminAction{
				AccountID: "acc-1", Action: "login/pat", Method: "POST",
				Body: []byte(`{"pat":"tok"}`),
			})
			var op *OperationError
			if !errors.As(err, &op) || op.Code != tc.want {
				t.Fatalf("err=%v want code %q", err, tc.want)
			}
			for _, name := range log.names {
				if name == "runtime.WorkerAdmin" {
					t.Fatalf("real PAT failure must not forward to the worker: %v", log.names)
				}
			}
		})
	}
}

// A successful PAT login must record the credential type so the card shows
// "pat" (which also enables export and the type filter), not the create-time
// default "none".
func TestAccountsLoginPATRecordsAuthType(t *testing.T) {
	svc, runtime, store, _ := newTestServices()
	store.accounts["acc-1"] = accounts.Account{ID: "acc-1", Provider: "qoder"}
	svc.Accounts.Providers = providers.NewRegistry()
	svc.Accounts.Providers.Register(providers.Adapter{ID: "qoder", Credential: stubImporter{
		format: "qoder-pat-v1", payload: []byte("a-valid-pat-value-123456"), ready: true,
	}})
	result, err := svc.Accounts.Admin(context.Background(), AccountAdminAction{
		AccountID: "acc-1", Action: "login/pat", Method: "POST",
		Body: []byte(`{"pat":"a-valid-pat-value-123456"}`),
	})
	if err != nil {
		t.Fatalf("login/pat err = %v", err)
	}
	if result.Kind != "login_complete" {
		t.Fatalf("kind = %q", result.Kind)
	}
	if got := store.accounts["acc-1"].AuthType; got != "pat" {
		t.Fatalf("auth_type = %q, want pat", got)
	}
	if store.payloadFormats["acc-1"] != "qoder-pat-v1" {
		t.Fatalf("payload format = %q", store.payloadFormats["acc-1"])
	}
	if len(runtime.started) != 1 || runtime.started[0] != "acc-1" {
		t.Fatalf("account not started after PAT login: %+v", runtime.started)
	}
}

// Exporting a PAT-backed Qoder account must return the portable credential
// payload, not fail trying to read the (absent) legacy CLI blob.
func TestAccountsExportQoderPATUsesPayload(t *testing.T) {
	svc, _, store, _ := newTestServices()
	svc.Accounts.Exporter = CredentialExportCodec{Ring: testKeyring(t)}
	store.accounts["acc-1"] = accounts.Account{ID: "acc-1", Provider: "qoder", AuthType: "pat"}
	store.payloads["acc-1"] = []byte("a-valid-pat-value-123456")
	store.payloadFormats["acc-1"] = "qoder-pat-v1"

	exported, err := svc.Accounts.Export(context.Background(), "acc-1")
	if err != nil {
		t.Fatalf("export err = %v", err)
	}
	decoded, decodeErr := svc.Accounts.DecodeEncryptedExportCredential(exported.SourceAccountID, exported.Format, exported.Credential)
	if decodeErr != nil || exported.Format != "qoder-pat-v1" || string(decoded) != "a-valid-pat-value-123456" {
		t.Fatalf("export = %+v", exported)
	}
}

// When the provider has no PAT importer, login/pat must fall back to the legacy
// worker path (old qoder-native blob accounts).
func TestAccountsAdminLoginPATFallsBackOnlyOnProviderUnsupported(t *testing.T) {
	svc, runtime, store, _ := newTestServices()
	store.accounts["acc-1"] = accounts.Account{ID: "acc-1", Provider: "qoder"}
	svc.Accounts.Providers = providers.NewRegistry()
	svc.Accounts.Providers.Register(providers.Adapter{ID: "qoder"}) // no Credential importer

	result, err := svc.Accounts.Admin(context.Background(), AccountAdminAction{
		AccountID: "acc-1", Action: "login/pat", Method: "POST",
		Body: []byte(`{"pat":"tok"}`),
	})
	if err != nil || result.Kind != "worker" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if runtime.adminReq.Action != "login/pat" {
		t.Fatalf("worker action=%q", runtime.adminReq.Action)
	}
}
