package zhipu

import (
	"context"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Keepalive performs a real catalog read. Zhipu's Probe is a local key
// presence check, so this is the only cheap upstream confirmation that an idle
// API key is still accepted.
func (c *Client) Keepalive(ctx context.Context, accountID string) (providers.AccountHealth, error) {
	if _, err := c.Models(ctx, accountID); err != nil {
		return providers.AccountHealth{LastError: err.Error()}, err
	}
	return providers.AccountHealth{Ready: true}, nil
}
