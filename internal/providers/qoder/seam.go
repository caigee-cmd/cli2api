package qoder

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// workerSeam adapts Qoder's legacy per-account worker protocol onto the
// provider-neutral providers.WorkerRuntime seam. Runtime no longer imports this
// package: the Qoder Adapter carries the seam (Adapter.Worker) and a package
// init registration keeps bare registries/tests working.
type workerSeam struct{}

var _ providers.WorkerRuntime = workerSeam{}

func init() {
	providers.SetDefaultWorkerRuntime(workerSeam{})
}

func (workerSeam) AdminAction(action string) (providers.AdminSpec, bool) {
	spec, ok := AdminAction(action)
	if !ok {
		return providers.AdminSpec{}, false
	}
	return providers.AdminSpec{
		Path:               spec.Path,
		WaitForAuthManager: spec.WaitForAuthManager,
		SyncAuth:           spec.SyncAuth,
	}, true
}

func (workerSeam) WaitForAuthManager(ctx context.Context, lookup func() (string, bool), proxyAPIKey string, timeout, interval time.Duration) (string, error) {
	return WaitForAuthManager(ctx, lookup, proxyAPIKey, timeout, interval)
}

func (workerSeam) LoginCompleteAuthType(syncAuth string, responseBody []byte) string {
	return LoginCompleteAuthType(syncAuth, responseBody)
}

func (workerSeam) WorkerAdmin(ctx context.Context, workerURL, accountID, proxyAPIKey, method, path, contentType string, body []byte) (int, http.Header, []byte, error) {
	// The runtime admin hop has always been account-agnostic (the worker
	// already belongs to one account), so accountID is intentionally unused.
	client := WorkerClient{
		HTTP:        providers.NewHTTPClient(120 * time.Second),
		ProxyAPIKey: proxyAPIKey,
	}
	return client.Admin(ctx, workerURL, method, path, contentType, body)
}

func (workerSeam) WorkerHealth(ctx context.Context, workerURL, proxyAPIKey string) (providers.WorkerHealth, int, error) {
	client := WorkerClient{HTTP: providers.NewHTTPClient(2 * time.Second), ProxyAPIKey: proxyAPIKey}
	health, status, err := client.Health(ctx, workerURL)
	if err != nil {
		return providers.WorkerHealth{}, status, err
	}
	return providers.WorkerHealth{
		OK:             health.OK,
		Ready:          health.Ready,
		Hot:            health.Hot,
		UID:            health.UID,
		InFlight:       health.InFlight,
		LastError:      health.LastError,
		HasAuthManager: health.HasAuthManager,
	}, status, nil
}

func (workerSeam) WorkerModels(ctx context.Context, workerURL, proxyAPIKey string) ([]providers.ModelInfo, int, string, error) {
	client := WorkerClient{
		HTTP:        providers.NewHTTPClient(15 * time.Second),
		ProxyAPIKey: proxyAPIKey,
	}
	entries, status, rawBody, err := client.Models(ctx, workerURL, true)
	if err != nil {
		return nil, status, rawBody, err
	}
	for _, entry := range entries {
		ApplyModelPricing(entry)
		ApplyModelContext(entry)
	}
	return ModelInfos(entries), status, rawBody, nil
}

func (workerSeam) WorkerQuota(ctx context.Context, workerURL, proxyAPIKey string, force bool) (*providers.WorkerQuota, error) {
	client := WorkerClient{
		HTTP:        providers.NewHTTPClient(5 * time.Second),
		ProxyAPIKey: proxyAPIKey,
	}
	snapshot, err := client.Quota(ctx, workerURL, force)
	if err != nil || snapshot == nil {
		return nil, err
	}
	return &providers.WorkerQuota{
		Used:                     snapshot.Used,
		Total:                    snapshot.Total,
		Remaining:                snapshot.Remaining,
		Percentage:               snapshot.Percentage,
		Unit:                     snapshot.Unit,
		Exceeded:                 snapshot.Exceeded,
		FetchedAt:                snapshot.FetchedAt,
		HasAddOn:                 snapshot.HasAddOn,
		AddOnUsed:                snapshot.AddOnUsed,
		AddOnTotal:               snapshot.AddOnTotal,
		AddOnRemaining:           snapshot.AddOnRemaining,
		AddOnUnit:                snapshot.AddOnUnit,
		AddOnAvailable:           snapshot.AddOnAvailable,
		HasResourcePackage:       snapshot.HasResourcePackage,
		ResourcePackageUsed:      snapshot.ResourcePackageUsed,
		ResourcePackageTotal:     snapshot.ResourcePackageTotal,
		ResourcePackageRemaining: snapshot.ResourcePackageRemaining,
		ResourcePackageUnit:      snapshot.ResourcePackageUnit,
		ResourcePackageAvailable: snapshot.ResourcePackageAvailable,
	}, nil
}

// seamCredentialStore bridges providers.NativeCredentialStore onto the
// accounts-typed store MaterializeHome/SyncCredential already use.
type seamCredentialStore struct {
	inner providers.NativeCredentialStore
}

func (s seamCredentialStore) LoadCredential(ctx context.Context, accountID string) (accounts.NativeCredential, error) {
	credential, err := s.inner.LoadNativeCredential(ctx, accountID)
	if errors.Is(err, providers.ErrCredentialNotFound) {
		return accounts.NativeCredential{}, accounts.ErrAccountNotFound
	}
	if err != nil {
		return accounts.NativeCredential{}, err
	}
	return accounts.NativeCredential{UserBlob: credential.UserBlob, MachineID: credential.MachineID}, nil
}

func (s seamCredentialStore) SaveCredential(ctx context.Context, accountID, authType string, credential accounts.NativeCredential) error {
	return s.inner.SaveNativeCredential(ctx, accountID, authType, providers.NativeCredential{
		UserBlob:  credential.UserBlob,
		MachineID: credential.MachineID,
	})
}

func (workerSeam) MaterializeHome(ctx context.Context, store providers.NativeCredentialStore, accountID, region, home string) error {
	return MaterializeHome(ctx, seamCredentialStore{inner: store}, accounts.Account{ID: accountID, ProviderRegion: region}, home)
}

func (workerSeam) SyncCredential(ctx context.Context, store providers.NativeCredentialStore, accountID, region, home, authType string) error {
	return SyncCredential(ctx, seamCredentialStore{inner: store}, accounts.Account{ID: accountID, ProviderRegion: region}, home, authType)
}

func (workerSeam) NewWorkerStarter(cfg providers.WorkerStartConfig) providers.WorkerStarter {
	return &seamStarter{Starter: &Starter{Config: seamStarterConfig(cfg)}}
}

func (workerSeam) StarterEnv(cfg providers.WorkerStartConfig, account providers.WorkerAccount, home string, port int) ([]string, error) {
	return StarterEnv(seamStarterConfig(cfg), seamAccount(account), home, port)
}

func (workerSeam) RuntimePaths(cfg providers.WorkerStartConfig, region, home string) (providers.WorkerPaths, error) {
	spec, err := RuntimeSpec(cfg.CLIPath, cfg.CNCLIPath, region, home)
	if err != nil {
		return providers.WorkerPaths{}, err
	}
	return providers.WorkerPaths{
		CLIPath:   spec.CLIPath,
		Site:      spec.Site,
		ConfigDir: spec.ConfigDir,
		ConfigEnv: spec.ConfigEnv,
	}, nil
}

func (workerSeam) InProcessCredentialFormat() string {
	return PATCredentialFormat
}

func seamStarterConfig(cfg providers.WorkerStartConfig) StarterConfig {
	return StarterConfig{
		NodeBinary:     cfg.NodeBinary,
		DaemonPath:     cfg.DaemonPath,
		QoderCLIPath:   cfg.CLIPath,
		QoderCNCLIPath: cfg.CNCLIPath,
		TemplatePath:   cfg.TemplatePath,
		ProxyAPIKey:    cfg.ProxyAPIKey,
		ProxyURL:       cfg.ProxyURL,
		MaxLogWriters:  cfg.MaxLogWriters,
	}
}

func seamAccount(account providers.WorkerAccount) accounts.Account {
	return accounts.Account{
		ID:             account.ID,
		Provider:       "qoder",
		ProviderRegion: account.Region,
		ProxyURL:       account.ProxyURL,
		MaxInFlight:    account.MaxInFlight,
	}
}

type seamStarter struct {
	*Starter
}

func (s *seamStarter) Start(ctx context.Context, account providers.WorkerAccount, home string, port int) (providers.WorkerProcess, error) {
	process, err := s.Starter.Start(ctx, seamAccount(account), home, port)
	if err != nil {
		return nil, err
	}
	return process, nil
}
