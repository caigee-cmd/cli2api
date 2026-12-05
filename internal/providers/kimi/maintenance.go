package kimi

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// CredentialExpiry reports the stored access-token expiry.
func (c *Client) CredentialExpiry(ctx context.Context, accountID string) (time.Time, bool, error) {
	credential, err := c.loadCredential(ctx, accountID)
	if err != nil {
		return time.Time{}, false, err
	}
	refreshable := strings.TrimSpace(credential.RefreshToken) != ""
	if credential.ExpiresAt <= 0 {
		return time.Time{}, refreshable, nil
	}
	return time.Unix(credential.ExpiresAt, 0), refreshable, nil
}

// RefreshCredential uses the shared credential path (per-account lock, rotated
// refresh token persisted immediately).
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
