package freemilk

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

func (c *Client) chatRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions, stream bool) (*http.Response, providers.ResolvedChat, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	model := openaicompat.ResolveModel(options.Model, req.Model, "freemilk")
	if model == "" {
		model = strings.TrimSpace(req.Model)
	}
	mode, ok := c.modeForAccount(ctx, accountID, model)
	if !ok {
		return nil, providers.ResolvedChat{}, fmt.Errorf("freemilk has no chat mode for model %q", model)
	}
	ceiling := 0
	if hosted, ok := c.cachedModel(model); ok {
		ceiling = providers.DeclaredOutputCeiling(providers.ModelCapabilities{ContextWindow: hosted.ContextWindow})
	}
	payload, err := openaicompat.PrepareChatBodyWithCeiling(raw, model, stream, ceiling)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	payload = applyEnginePrepare(ctx, payload)
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	client.Timeout = 0
	accept := "text/event-stream"
	if !stream {
		accept = "application/json"
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.chatBase+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", accept)
	request.Header.Set("Cache-Control", "no-cache")
	request.Header.Set("User-Agent", UserAgent)
	request.Header.Set("Accept-Language", "en-US,en")
	request.Header.Set("x-milq-mode", mode)
	request.Header.Set("Authorization", "Bearer "+credential.AccessToken)
	response, err := client.Do(request)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if response.StatusCode >= 300 {
		defer response.Body.Close()
		payload, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		classified := Classify(response.StatusCode, string(payload))
		if classified.Message != "" {
			return nil, providers.ResolvedChat{}, &upstreamError{Status: classified.Status, Body: classified.Message}
		}
		return nil, providers.ResolvedChat{}, &upstreamError{Status: response.StatusCode, Body: string(payload)}
	}
	return response, providers.ResolvedChat{}, nil
}
