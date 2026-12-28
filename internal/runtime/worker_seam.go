package runtime

import (
	"context"
	"errors"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// workerRuntimeFor resolves the child-process worker seam for a provider.
// Registered adapters win; bare registries/tests fall back to the default seam
// registered by the concrete provider package.
func (m *Manager) workerRuntimeFor(providerID string) providers.WorkerRuntime {
	if m != nil && m.providers != nil {
		if adapter, ok := m.providers.Get(providerID); ok && adapter.Worker != nil {
			return adapter.Worker
		}
	}
	return providers.DefaultWorkerRuntime()
}

// nativeCredentialStore adapts the manager's AccountStore onto the narrow
// seam interface. Missing credentials surface as providers.ErrCredentialNotFound
// so provider seams can skip materializing an empty HOME.
type nativeCredentialStore struct {
	store AccountStore
}

func (s nativeCredentialStore) LoadNativeCredential(ctx context.Context, accountID string) (providers.NativeCredential, error) {
	if s.store == nil {
		return providers.NativeCredential{}, providers.ErrCredentialNotFound
	}
	credential, err := s.store.LoadCredential(ctx, accountID)
	if errors.Is(err, ErrAccountNotFound) {
		return providers.NativeCredential{}, providers.ErrCredentialNotFound
	}
	if err != nil {
		return providers.NativeCredential{}, err
	}
	return providers.NativeCredential{UserBlob: credential.UserBlob, MachineID: credential.MachineID}, nil
}

func (s nativeCredentialStore) SaveNativeCredential(ctx context.Context, accountID, authType string, credential providers.NativeCredential) error {
	if s.store == nil {
		return errors.New("account store unavailable")
	}
	return s.store.SaveCredential(ctx, accountID, authType, NativeCredential{
		UserBlob:  credential.UserBlob,
		MachineID: credential.MachineID,
	})
}

func workerStartConfig(config ManagerConfig) providers.WorkerStartConfig {
	return providers.WorkerStartConfig{
		NodeBinary:    config.NodeBinary,
		DaemonPath:    config.DaemonPath,
		CLIPath:       config.QoderCLIPath,
		CNCLIPath:     config.QoderCNCLIPath,
		TemplatePath:  config.TemplatePath,
		ProxyAPIKey:   config.ProxyAPIKey,
		ProxyURL:      config.ProxyURL,
		MaxLogWriters: config.MaxLogWriters,
	}
}

func workerAccount(account Account) providers.WorkerAccount {
	return providers.WorkerAccount{
		ID:          account.ID,
		Region:      account.ProviderRegion,
		ProxyURL:    account.ProxyURL,
		MaxInFlight: account.MaxInFlight,
	}
}

// workerQuotaSnapshot projects the neutral seam quota onto the persisted
// account snapshot type.
func workerQuotaSnapshot(quota *providers.WorkerQuota) *QuotaSnapshot {
	if quota == nil {
		return nil
	}
	return &QuotaSnapshot{
		Used:                     quota.Used,
		Total:                    quota.Total,
		Remaining:                quota.Remaining,
		Percentage:               quota.Percentage,
		Unit:                     quota.Unit,
		Exceeded:                 quota.Exceeded,
		FetchedAt:                quota.FetchedAt,
		HasAddOn:                 quota.HasAddOn,
		AddOnUsed:                quota.AddOnUsed,
		AddOnTotal:               quota.AddOnTotal,
		AddOnRemaining:           quota.AddOnRemaining,
		AddOnUnit:                quota.AddOnUnit,
		AddOnAvailable:           quota.AddOnAvailable,
		HasResourcePackage:       quota.HasResourcePackage,
		ResourcePackageUsed:      quota.ResourcePackageUsed,
		ResourcePackageTotal:     quota.ResourcePackageTotal,
		ResourcePackageRemaining: quota.ResourcePackageRemaining,
		ResourcePackageUnit:      quota.ResourcePackageUnit,
		ResourcePackageAvailable: quota.ResourcePackageAvailable,
	}
}
