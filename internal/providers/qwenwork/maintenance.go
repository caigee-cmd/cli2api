package qwenwork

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

// RefreshCredential renews through the same single-flight path the request
// path uses, so a background refresh and an in-flight chat can never consume
// the single-use refresh token twice.
func (c *Client) RefreshCredential(ctx context.Context, accountID string) error {
	credential, err := c.loadCredential(ctx, accountID)
	if err != nil {
		return err
	}
	if !credential.needsRefresh(time.Now()) {
		return nil
	}
	_, err = c.singleFlightRefresh(ctx, accountID, credential)
	return err
}
