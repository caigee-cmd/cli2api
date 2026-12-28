package minimaxcode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// MessagesStreamRaw relays the client's Anthropic Messages body to MiniMax Code.
func (c *Client) MessagesStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	resp, _, err := c.messagesRaw(ctx, accountID, raw, req, options, true)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	return resp, providers.ResolvedChat{}, nil
}

// MessagesNonStreamRaw returns the upstream Anthropic message JSON unchanged.
func (c *Client) MessagesNonStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (json.RawMessage, providers.ResolvedChat, error) {
	resp, _, err := c.messagesRaw(ctx, accountID, raw, req, options, false)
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
		return nil, providers.ResolvedChat{}, fmt.Errorf("minimaxcode returned a stream for a non-stream request")
	}
	if len(trimmed) == 0 || !json.Valid([]byte(trimmed)) {
		return nil, providers.ResolvedChat{}, fmt.Errorf("minimaxcode returned invalid JSON")
	}
	return json.RawMessage(body), providers.ResolvedChat{}, nil
}

func (c *Client) messagesRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions, stream bool) (*http.Response, string, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, "", err
	}
	models, err := c.Models(ctx, accountID)
	if err != nil {
		return nil, "", err
	}
	info, found := normalizedModelInfo(models, req.Model)
	maxOutput := 0
	if found {
		maxOutput = info.Capabilities.MaxOutput
	}
	model := strings.TrimSpace(options.Model)
	if model == "" && found {
		model = info.NativeModel
	}
	if model == "" {
		model = strings.TrimSpace(req.Model)
	}
	if !found && model == "" {
		return nil, "", &providers.Error{
			Kind:    accounts.KindModelNotAvailable,
			Status:  http.StatusNotFound,
			Message: fmt.Sprintf("minimaxcode model %q is not available", req.Model),
		}
	}
	if found && strings.TrimSpace(options.Model) == "" {
		model = info.NativeModel
	}
	payload, _, err := translate.RewriteAnthropicMessagesBody(raw, model, stream)
	if err != nil {
		return nil, "", err
	}
	if limit := providers.ResolveMaxOutputTokens(req, maxOutput, 0); limit > 0 {
		var body map[string]any
		if err := json.Unmarshal(payload, &body); err != nil {
			return nil, "", err
		}
		body["max_tokens"] = limit
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, "", err
		}
	}
	endpoint := credential.agentBase() + messagesPath
	makeRequest := func(token string) (*http.Request, error) {
		reqHTTP, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		reqHTTP.Header.Set("Content-Type", "application/json")
		reqHTTP.Header.Set("Accept", "application/json, text/event-stream")
		reqHTTP.Header.Set("Authorization", "Bearer "+token)
		reqHTTP.Header.Set("X-Api-Key", "sk-xxx")
		reqHTTP.Header.Set("Anthropic-Version", AnthropicVersion)
		reqHTTP.Header.Set("User-Agent", UserAgent)
		reqHTTP.Header.Set("X-Mavis-Agent-Id", AgentID)
		_, zoneOffset := time.Now().Zone()
		reqHTTP.Header.Set("X-Mavis-Timezone-Offset", fmt.Sprintf("%d", -zoneOffset))
		reqHTTP.Header.Set("X-Mavis-Session-Id", sessionHeader(ctx, accountID))
		return reqHTTP, nil
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, "", err
	}
	httpReq, err := makeRequest(credential.AccessToken)
	if err != nil {
		return nil, "", err
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, "", &providers.Error{Kind: accounts.KindUnavailable, Status: http.StatusBadGateway, Message: err.Error()}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		payloadErr, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if Classify(resp.StatusCode, string(payloadErr)).Kind == accounts.KindModelNotAvailable {
			return nil, "", newProviderError(resp.StatusCode, string(payloadErr))
		}
		refreshed, refreshErr := c.forceRefresh(ctx, accountID, credential.AccessToken)
		if refreshErr != nil {
			return nil, "", refreshErr
		}
		httpReq, err = makeRequest(refreshed.AccessToken)
		if err != nil {
			return nil, "", err
		}
		resp, err = client.Do(httpReq)
		if err != nil {
			return nil, "", &providers.Error{Kind: accounts.KindUnavailable, Status: http.StatusBadGateway, Message: err.Error()}
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		payloadErr, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, "", newProviderError(resp.StatusCode, string(payloadErr))
	}
	return resp, model, nil
}
