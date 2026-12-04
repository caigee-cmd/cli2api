package trae

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// CredentialExpiry reports the stored access-token expiry. A refresh token
// that has already expired is reported as not refreshable: the maintenance loop
// must not keep retrying it, and the next probe/login check owns that verdict.
func (c *Client) CredentialExpiry(ctx context.Context, accountID string) (time.Time, bool, error) {
	_, payload, err := c.store.LoadCredentialPayload(ctx, accountID)
	if err != nil {
		return time.Time{}, false, err
	}
	credential, err := DecodeCredential(payload)
	if err != nil {
		return time.Time{}, false, err
	}
	now := time.Now()
	refreshable := strings.TrimSpace(credential.RefreshToken) != "" && !credential.refreshExpired(now)
	if credential.ExpiresAt <= 0 {
		return time.Time{}, refreshable, nil
	}
	return time.Unix(credential.ExpiresAt, 0), refreshable, nil
}

// RefreshCredential renews through the device-bound exchange and persists the
// result. Unlike c.refreshCredential, it does not observe login_required on
// every error: only a definitive auth refusal becomes ErrCredentialRejected, so
// a transient network failure is retried instead of flipping the account.
func (c *Client) RefreshCredential(ctx context.Context, accountID string) error {
	_, payload, err := c.store.LoadCredentialPayload(ctx, accountID)
	if err != nil {
		return err
	}
	credential, err := DecodeCredential(payload)
	if err != nil {
		return err
	}
	now := time.Now()
	if credential.refreshExpired(now) {
		return fmt.Errorf("%w: trae refresh token expired", providers.ErrCredentialRejected)
	}
	if !credential.needsRefresh(now) {
		return nil
	}
	refreshed, err := c.ExchangeToken(ctx, accountID, credential)
	if err != nil {
		var providerErr *providers.Error
		if errors.As(err, &providerErr) && providerErr.Kind == accounts.KindAuth {
			return fmt.Errorf("%w: %s", providers.ErrCredentialRejected, providerErr.Message)
		}
		return err
	}
	encoded, err := refreshed.Encode()
	if err != nil {
		return err
	}
	return c.store.SaveCredentialPayload(ctx, accountID, CredentialFormat, encoded)
}
