package codearts

import (
	"context"
	"errors"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// CredentialExpiry reports the STS expiry. The STS trio is short-lived, so an
// idle account goes dead long before a chat arrives; the maintenance loop
// rotates it ahead of time.
func (c *Client) CredentialExpiry(ctx context.Context, accountID string) (time.Time, bool, error) {
	credential, err := c.loadCredential(ctx, accountID)
	if err != nil {
		return time.Time{}, false, err
	}
	return credential.Expiry(), credential.CanRefresh(), nil
}

// RefreshCredential goes through c.credential: that path holds the per-account
// lock shared with the request path and persists the rotated STS trio before
// returning. A single-use refresh token consumed twice would kill the account.
func (c *Client) RefreshCredential(ctx context.Context, accountID string) error {
	_, err := c.credential(ctx, accountID)
	if err == nil {
		return nil
	}
	var providerErr *providers.Error
	if errors.As(err, &providerErr) && providerErr.Kind == accounts.KindAuth {
		return errors.Join(providers.ErrCredentialRejected, err)
	}
	return err
}
