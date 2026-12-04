package minimaxcode

import (
	"context"
	"strings"
	"time"
)

// CredentialExpiry reports the stored access-token expiry without calling
// upstream.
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

// RefreshCredential goes through c.credential so the per-account lock and
// single-use refresh token are shared with the request path.
func (c *Client) RefreshCredential(ctx context.Context, accountID string) error {
	_, err := c.credential(ctx, accountID)
	return err
}
