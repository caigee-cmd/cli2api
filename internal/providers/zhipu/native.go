package zhipu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/providers/openaicompat"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ChatStreamRaw relays the client's OpenAI chat body with model/stream rewrite.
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
		return nil, providers.ResolvedChat{}, fmt.Errorf("zhipu returned a stream for a non-stream request")
	}
	if len(trimmed) == 0 || !json.Valid([]byte(trimmed)) {
		return nil, providers.ResolvedChat{}, fmt.Errorf("zhipu returned invalid JSON")
	}
	return json.RawMessage(body), resolved, nil
}

func (c *Client) chatRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions, stream bool) (*http.Response, providers.ResolvedChat, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	model := openaicompat.ResolveModel(options.Model, req.Model, "zhipu", "glm")
	if model == "" {
		model = resolveModel(req.Model)
	}
	if model == "" {
		return nil, providers.ResolvedChat{}, newProviderError(400, "zhipu model is required")
	}
	payload, err := openaicompat.PrepareChatBody(raw, model, stream, options.DropSystemPrompt)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	payload = applyEnginePrepare(ctx, payload)
	base, err := credential.ChatBase()
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	accept := "text/event-stream"
	if !stream {
		accept = "application/json"
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, chatEndpoint(base, "/v1/chat/completions"), bytes.NewReader(payload))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+credential.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", accept)
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, providers.ResolvedChat{}, newProviderError(resp.StatusCode, string(body))
	}
	return resp, providers.ResolvedChat{}, nil
}
