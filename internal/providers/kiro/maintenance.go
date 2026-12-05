package kiro

import (
	"context"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// CredentialExpiry reports the stored access-token expiry. API-key credentials
// have no refresh material and are left to the keepalive/quota path.
func (c *Client) CredentialExpiry(ctx context.Context, accountID string) (time.Time, bool, error) {
	_, payload, err := c.store.LoadCredentialPayload(ctx, accountID)
	if err != nil {
		return time.Time{}, false, err
	}
	cred, err := DecodeCredential(payload)
	if err != nil {
		return time.Time{}, false, err
	}
	refreshable := !cred.isAPIKey() && strings.TrimSpace(cred.RefreshToken) != ""
	if cred.ExpiresAt <= 0 {
		return time.Time{}, refreshable, nil
	}
	return time.Unix(cred.ExpiresAt, 0), refreshable, nil
}

// RefreshCredential goes through c.credential, which serializes one refresh per
// account and persists the result.
func (c *Client) RefreshCredential(ctx context.Context, accountID string) error {
	_, err := c.credential(ctx, accountID)
	return err
}

// Keepalive performs one real usage read. Kiro's Probe is deliberately local,
// so a quota read is the cheapest upstream confirmation that the credential,
// profile ARN, and region still work.
func (c *Client) Keepalive(ctx context.Context, accountID string) (providers.AccountHealth, error) {
	if _, err := c.Quota(ctx, accountID); err != nil {
		return providers.AccountHealth{LastError: err.Error()}, err
	}
	return providers.AccountHealth{Ready: true}, nil
}
