package codearts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/providers/openaicompat"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ChatStreamRaw relays the client's OpenAI chat body through the signed
// CodeArts chat endpoint.
func (c *Client) ChatStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	return c.chatRaw(ctx, accountID, raw, req, options, true)
}

// ChatNonStreamRaw relays with stream=false and returns upstream JSON.
func (c *Client) ChatNonStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (json.RawMessage, providers.ResolvedChat, error) {
	resp, resolved, err := c.chatRaw(ctx, accountID, raw, req, options, false)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "event:") || strings.HasPrefix(trimmed, "data:") {
		return nil, providers.ResolvedChat{}, fmt.Errorf("codearts returned a stream for a non-stream request")
	}
	if len(trimmed) == 0 || !json.Valid([]byte(trimmed)) {
		return nil, providers.ResolvedChat{}, fmt.Errorf("codearts returned invalid JSON")
	}
	return json.RawMessage(body), resolved, nil
}

func (c *Client) chatRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions, stream bool) (*http.Response, providers.ResolvedChat, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if _, _, ok := c.cachedCatalog(accountID); !ok {
		_, _ = c.Models(ctx, accountID)
	}
	model := openaicompat.ResolveModel(options.Model, req.Model, "codearts")
	if model == "" || model == "auto" {
		return nil, providers.ResolvedChat{}, &providers.Error{
			Kind:    accounts.KindInvalidRequest,
			Status:  http.StatusBadRequest,
			Message: "codearts model is required",
		}
	}
	payload, err := openaicompat.PrepareChatBody(raw, model, stream)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if maximum := c.modelCapabilities(accountID, model).MaxOutput; maximum > 0 {
		var body map[string]any
		decoder := json.NewDecoder(bytes.NewReader(payload))
		decoder.UseNumber()
		if err := decoder.Decode(&body); err != nil {
			return nil, providers.ResolvedChat{}, err
		}
		applyOutputLimit(body, req, maximum)
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, providers.ResolvedChat{}, err
		}
	}
	resp, err := c.sendChat(ctx, accountID, credential, payload, model)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if Classify(resp.StatusCode, string(body)).Kind == accounts.KindModelNotAvailable {
			c.markModelUnusable(accountID, model)
			return nil, providers.ResolvedChat{}, newProviderError(resp.StatusCode, string(body))
		}
		refreshed, refreshErr := c.forceRefresh(ctx, accountID, credential.SecurityToken)
		if refreshErr != nil {
			return nil, providers.ResolvedChat{}, refreshErr
		}
		resp, err = c.sendChat(ctx, accountID, refreshed, payload, model)
		if err != nil {
			return nil, providers.ResolvedChat{}, err
		}
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if modelUnavailableBody(string(body)) {
			c.markModelUnusable(accountID, model)
		}
		return nil, providers.ResolvedChat{}, newProviderError(resp.StatusCode, string(body))
	}
	c.markModelUsable(accountID, model)
	return resp, providers.ResolvedChat{}, nil
}
