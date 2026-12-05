package custom

import (
	"context"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Quota is absent: a custom endpoint exposes no portable subscription or
// balance surface, and inventing one from the model route would be fiction.
func (c *Client) Quota(context.Context, string) (*providers.QuotaInfo, error) {
	return nil, nil
}
