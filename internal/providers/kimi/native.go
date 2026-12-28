package kimi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/providers/openaicompat"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ChatStreamRaw relays the client's OpenAI chat body with model/stream rewrite.
func (c *Client) ChatStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	return c.chatRaw(ctx, accountID, raw, req, options, true)
}

func (c *Client) chatRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions, stream bool) (*http.Response, providers.ResolvedChat, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	model := openaicompat.ResolveModel(options.Model, req.Model, "kimi", "kimicode")
	if model == "" {
		model = resolveModel(req.Model)
	}
	if model == "" {
		return nil, providers.ResolvedChat{}, newProviderError(400, "kimi model is required")
	}
	ceiling := 0
	if info, ok := c.lookupModel(accountID, model); ok {
		ceiling = providers.DeclaredOutputCeiling(info.Capabilities)
	}
	payload, err := openaicompat.PrepareChatBodyWithCeiling(raw, model, stream, ceiling)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	payload = applyEnginePrepare(ctx, payload)
	resp, err := c.postChat(ctx, accountID, credential, payload)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if Classify(resp.StatusCode, string(body)).Kind == accounts.KindModelNotAvailable {
			return nil, providers.ResolvedChat{}, newProviderError(resp.StatusCode, string(body))
		}
		refreshed, refreshErr := c.forceRefresh(ctx, accountID, credential.AccessToken)
		if refreshErr != nil {
			return nil, providers.ResolvedChat{}, refreshErr
		}
		resp, err = c.postChat(ctx, accountID, refreshed, payload)
		if err != nil {
			return nil, providers.ResolvedChat{}, err
		}
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, providers.ResolvedChat{}, newProviderError(resp.StatusCode, string(body))
	}
	return resp, providers.ResolvedChat{}, nil
}
