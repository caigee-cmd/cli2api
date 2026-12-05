package workbuddy

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// CredentialExpiry reports the stored access-token expiry without calling
// upstream. WorkBuddy access tokens are short-lived (about an hour), so the
// maintenance loop can rotate them before an idle account goes dead.
func (c *Client) CredentialExpiry(ctx context.Context, accountID string) (time.Time, bool, error) {
	_, payload, err := c.store.LoadCredentialPayload(ctx, accountID)
	if err != nil {
		return time.Time{}, false, err
	}
	credential, err := DecodeCredential(payload)
	if err != nil {
		return time.Time{}, false, err
	}
	refreshable := strings.TrimSpace(credential.RefreshToken) != ""
	if credential.ExpiresAt <= 0 {
		return time.Time{}, refreshable, nil
	}
	return time.Unix(credential.ExpiresAt, 0), refreshable, nil
}

// RefreshCredential renews the access token and persists the rotated pair.
// c.credential() swallows a failed refresh so a chat request can still try the
// stale token; this path reports it, then retries once explicitly so the
// maintenance loop's backoff only starts when the refresh really failed.
func (c *Client) RefreshCredential(ctx context.Context, accountID string) error {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return err
	}
	if credential.ExpiresAt > 0 && time.Now().Add(2*time.Minute).Unix() < credential.ExpiresAt {
		return nil
	}
	refreshed, err := c.Refresh(ctx, accountID, credential)
	if err != nil {
		return err
	}
	if refreshed.ExpiresAt > 0 && time.Now().Add(2*time.Minute).Unix() >= refreshed.ExpiresAt {
		return fmt.Errorf("%w: workbuddy refresh did not renew the access token", providers.ErrCredentialRejected)
	}
	return nil
}
