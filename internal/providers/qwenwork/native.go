package qwenwork

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ChatStreamRaw declares the native chat entry. QwenWork's upstream is a
// proprietary agent document, so the OpenAI body cannot be relayed; this
// rebuilds through ChatStream while keeping PreferNativeChat available for
// routing that expects a NativeChat slot.
func (c *Client) ChatStreamRaw(ctx context.Context, accountID string, _ json.RawMessage, req translate.ChatRequest, _ providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	return c.ChatStream(ctx, accountID, req)
}
