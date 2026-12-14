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
	"github.com/caigee-cmd/cli2api/internal/translate"
)

const chatMaxTokens = 128000

type chatBody struct {
	Model           string          `json:"model"`
	Messages        json.RawMessage `json:"messages"`
	Stream          bool            `json:"stream"`
	StreamOptions   map[string]bool `json:"stream_options,omitempty"`
	MaxTokens       int             `json:"max_tokens,omitempty"`
	ReasoningEffort string          `json:"reasoning_effort,omitempty"`
	Tools           json.RawMessage `json:"tools,omitempty"`
	ToolChoice      json.RawMessage `json:"tool_choice,omitempty"`
}

func (c *Client) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	response, resolved, err := c.ChatStream(ctx, accountID, req)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	defer response.Body.Close()
	outcome, err := collectStream(response.Body, req.Model)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	outcome.ReasoningLevel = resolved.ReasoningLevel
	return outcome, nil
}

func (c *Client) ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	mode, ok := c.modeForAccount(ctx, accountID, req.Model)
	if !ok {
		return nil, providers.ResolvedChat{}, fmt.Errorf("freemilk has no chat mode for model %q", req.Model)
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	client.Timeout = 0
	hosted, _ := c.cachedModel(req.Model)
	body, level, err := buildChatBody(req, hosted.Reasoning)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.chatBase+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream")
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
	return response, providers.ResolvedChat{ReasoningLevel: level}, nil
}

func buildChatBody(req translate.ChatRequest, reasoning bool) (chatBody, string, error) {
	messages, err := json.Marshal(translate.NormalizeChatMessages(req.Messages))
	if err != nil {
		return chatBody{}, "", err
	}
	var wireMessages []any
	if err := json.Unmarshal(messages, &wireMessages); err != nil {
		return chatBody{}, "", err
	}
	translate.SanitizeOpenAIWireMessages(map[string]any{"messages": wireMessages})
	messages, err = json.Marshal(wireMessages)
	if err != nil {
		return chatBody{}, "", err
	}
	body := chatBody{
		Model:     req.Model,
		Messages:  messages,
		Stream:    true,
		MaxTokens: chatMaxTokens,
		StreamOptions: map[string]bool{
			"include_usage": true,
		},
	}
	if len(req.Tools) > 0 && string(req.Tools) != "null" {
		body.Tools = req.Tools
	}
	if len(req.ToolChoice) > 0 && string(req.ToolChoice) != "null" {
		body.ToolChoice = req.ToolChoice
	}
	level := reasoningLevel(req, reasoning)
	if level != "" {
		body.ReasoningEffort = level
	}
	return body, level, nil
}

func reasoningLevel(req translate.ChatRequest, reasoning bool) string {
	if !reasoning {
		return ""
	}
	raw := strings.Trim(string(req.ReasoningEffort), `"`)
	raw = strings.ToLower(strings.TrimSpace(raw))
	switch raw {
	case "low", "medium", "high":
		return raw
	case "":
		return "high"
	default:
		return "high"
	}
}

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

func collectStream(reader io.Reader, model string) (providers.ChatOutcome, error) {
	payload, err := io.ReadAll(io.LimitReader(reader, 8<<20))
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	var content, reasoning, finish strings.Builder
	outcome := providers.ChatOutcome{Model: model}
	for _, line := range strings.Split(string(payload), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk streamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Usage.PromptTokens > 0 || chunk.Usage.CompletionTokens > 0 {
			outcome.PromptTokens = chunk.Usage.PromptTokens
			outcome.CompletionTokens = chunk.Usage.CompletionTokens
			outcome.UsageSource = "upstream"
		}
		for _, choice := range chunk.Choices {
			content.WriteString(choice.Delta.Content)
			reasoning.WriteString(choice.Delta.ReasoningContent)
			if choice.FinishReason != "" {
				finish.Reset()
				finish.WriteString(choice.FinishReason)
			}
		}
	}
	outcome.Content = content.String()
	outcome.Reasoning = reasoning.String()
	outcome.FinishReason = finish.String()
	return outcome, nil
}
