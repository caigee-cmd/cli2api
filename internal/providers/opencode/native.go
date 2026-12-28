package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/providers/openaicompat"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ChatStreamRaw relays the client's OpenAI chat body when the selected model
// speaks chat-completions. Other OpenCode wires fall back to ChatStream so
// PreferNativeChat never hard-fails on a multi-protocol catalog.
func (c *Client) ChatStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	account, err := c.account(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	model := openaicompat.ResolveModel(options.Model, req.Model, "opencode")
	if model == "" {
		model = modelID(req.Model)
	}
	protocol, err := routeProtocol(account.ProviderRegion, model)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if protocol != protoChat {
		return c.ChatStream(ctx, accountID, req)
	}
	payload, err := openaicompat.PrepareChatBodyWithCeiling(raw, model, true, providers.DeclaredOutputCeiling(c.capsFor(accountID, model)))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	payload = applyEnginePrepare(ctx, payload)
	base, err := chatBase(account.ProviderRegion, credential)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, joinEndpoint(base, pathChat), bytes.NewReader(payload))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+credential.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream, application/json")
	httpReq.Header.Set("User-Agent", userAgent())
	httpReq.Header.Set(headerSession, sessionID(ctx, accountID, &req))
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, providers.ResolvedChat{}, &providers.Error{Kind: accounts.KindUnavailable, Status: http.StatusBadGateway, Message: err.Error()}
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, providers.ResolvedChat{}, newProviderError(resp.StatusCode, string(body))
	}
	normalized, err := ensureChatSSE(resp, model)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	return normalized, providers.ResolvedChat{}, nil
}
