package control

import (
	"context"

	"github.com/caigee-cmd/cli2api/internal/providers/custom"
)

func (a *Accounts) CustomUsageQuery(ctx context.Context, id string) (custom.UsageQueryView, error) {
	account, err := a.GetStored(ctx, id)
	if err != nil {
		return custom.UsageQueryView{}, err
	}
	if account.Provider != custom.ProviderID {
		return custom.UsageQueryView{}, operationError("provider_unsupported", "usage query is only available for Custom API accounts")
	}
	_, payload, err := a.LoadCredentialPayload(ctx, id)
	if err != nil {
		return custom.UsageQueryView{}, err
	}
	credential, err := custom.DecodeCredential(payload)
	if err != nil {
		return custom.UsageQueryView{}, err
	}
	return credential.UsageView(), nil
}

func (a *Accounts) SaveCustomUsageQuery(ctx context.Context, id string, input custom.UsageQueryInput) (custom.UsageQueryView, error) {
	account, err := a.GetStored(ctx, id)
	if err != nil {
		return custom.UsageQueryView{}, err
	}
	if account.Provider != custom.ProviderID {
		return custom.UsageQueryView{}, operationError("provider_unsupported", "usage query is only available for Custom API accounts")
	}
	_, payload, err := a.LoadCredentialPayload(ctx, id)
	if err != nil {
		return custom.UsageQueryView{}, err
	}
	credential, err := custom.DecodeCredential(payload)
	if err != nil {
		return custom.UsageQueryView{}, err
	}
	credential, err = credential.WithUsageQuery(input)
	if err != nil {
		return custom.UsageQueryView{}, err
	}
	encoded, err := credential.Encode()
	if err != nil {
		return custom.UsageQueryView{}, err
	}
	if err := a.store().SaveCredentialPayload(ctx, id, custom.CredentialFormat, encoded); err != nil {
		return custom.UsageQueryView{}, err
	}
	return credential.UsageView(), nil
}
