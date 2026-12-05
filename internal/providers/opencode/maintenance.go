package opencode

import (
	"context"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Keepalive performs a real catalog read so an idle credential is periodically
// checked against the upstream rather than only at boot.
func (c *Client) Keepalive(ctx context.Context, accountID string) (providers.AccountHealth, error) {
	if _, err := c.Models(ctx, accountID); err != nil {
		return providers.AccountHealth{LastError: err.Error()}, err
	}
	return providers.AccountHealth{Ready: true}, nil
}
