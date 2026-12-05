package codex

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

// RefreshCredential renews outside c.credential's unconditional
// login_required observation: only a definitive auth refusal is tagged as
// rejected, so a transient token-endpoint outage is retried by the loop.
func (c *Client) RefreshCredential(ctx context.Context, accountID string) error {
	_, payload, err := c.store.LoadCredentialPayload(ctx, accountID)
	if err != nil {
		return err
	}
	stored, err := DecodeCredential(payload)
	if err != nil {
		return err
	}
	effective, err := stored.EffectiveForRequest(ClientUserAgentFromContext(ctx))
	if err != nil {
		return err
	}
	if !effective.needsRefresh(time.Now()) {
		return nil
	}
	refreshed, err := c.refreshTokens(ctx, accountID, stored, effective)
	if err != nil {
		var providerErr *providers.Error
		if errors.As(err, &providerErr) && providerErr.Kind == accounts.KindAuth {
			return errors.Join(providers.ErrCredentialRejected, err)
		}
		return err
	}
	encoded, err := refreshed.Encode()
	if err != nil {
		return err
	}
	if err := c.store.SaveCredentialPayload(ctx, accountID, CredentialFormat, encoded); err != nil {
		return err
	}
	return nil
}

// Keepalive reads usage when the upstream exposes it. A Sign in with ChatGPT
// credential has no readable usage endpoint, so it falls back to the catalog:
// both are real upstream requests, which is the point of the liveness task.
func (c *Client) Keepalive(ctx context.Context, accountID string) (providers.AccountHealth, error) {
	if quota, err := c.Quota(ctx, accountID); err == nil && quota != nil {
		return providers.AccountHealth{Ready: true}, nil
	}
	if _, err := c.Models(ctx, accountID); err != nil {
		return providers.AccountHealth{LastError: err.Error()}, err
	}
	return providers.AccountHealth{Ready: true}, nil
}
