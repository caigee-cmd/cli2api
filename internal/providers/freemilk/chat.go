package freemilk

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

const chatMaxTokens = 128000

// PrepareBody rewrites an OpenAI chat body for the v2 Spec+Hooks path (force
// SSE + sanitize gateway-only fields). Typed ChatRequest builds use buildChatBody.
func PrepareBody(src []byte) []byte {
	if len(src) == 0 {
		return src
	}
	var obj map[string]any
	if err := json.Unmarshal(src, &obj); err != nil {
		return src
	}
	prepareBodyObjLegacy(obj)
	out, err := json.Marshal(obj)
	if err != nil {
		return src
	}
	return out
}

func prepareBodyObjLegacy(obj map[string]any) {
	translate.SanitizeOpenAIWireMessages(obj)
	policy.ForceStreamTrue("freemilk", obj)
}

func applyEnginePrepare(ctx context.Context, payload []byte) []byte {
	return engine.MaybePrepareJSON(ctx, "freemilk", payload, func(m map[string]any) bool {
		if fn := loadEnginePrepare(); fn != nil {
			return fn(ctx, m)
		}
		return false
	})
}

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
	response = providers.CollectedBody(response, c.streamIdleTimeout)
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
	payload = applyEnginePrepare(ctx, payload)
	refreshed := false
	for {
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
		if response.StatusCode < 300 {
			return response, providers.ResolvedChat{ReasoningLevel: level}, nil
		}
		body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		response.Body.Close()
		if response.StatusCode != http.StatusUnauthorized || refreshed || credential.RefreshToken == "" {
			classified := Classify(response.StatusCode, string(body))
			if classified.Message != "" {
				return nil, providers.ResolvedChat{}, &upstreamError{Status: classified.Status, Body: classified.Message}
			}
			return nil, providers.ResolvedChat{}, &upstreamError{Status: response.StatusCode, Body: string(body)}
		}
		refreshed = true
		fresh, refreshErr := c.singleFlightRefresh(ctx, accountID, credential, true)
		if refreshErr != nil {
			classified := Classify(response.StatusCode, string(body))
			if classified.Message != "" {
				return nil, providers.ResolvedChat{}, &upstreamError{Status: classified.Status, Body: classified.Message}
			}
			return nil, providers.ResolvedChat{}, &upstreamError{Status: response.StatusCode, Body: string(body)}
		}
		credential = fresh
	}
}

func buildChatBody(req translate.ChatRequest, reasoning bool) (chatBody, string, error) {
	// Typed sanitize + one marshal: avoid Marshal→[]any→Sanitize→Marshal just to
	// strip gateway-only tool_result_* fields.
	messages, err := json.Marshal(translate.SanitizeChatMessages(translate.NormalizeChatMessages(req.Messages)))
	if err != nil {
		return chatBody{}, "", err
	}
	body := chatBody{
		Model:    req.Model,
		Messages: messages,
		Stream:   true,
	}
	// Pass-through: do not invent stream_options.include_usage when the client
	// omitted it. ChatRequest has no StreamOptions field, so omit stays omit.
	// Pass-through: only send max_tokens when the client set one. The FreeMilk
	// ceiling remains chatMaxTokens as a clamp, not an invented default.
	if n, ok := clientMaxTokens(req); ok {
		if n > chatMaxTokens {
			n = chatMaxTokens
		}
		body.MaxTokens = n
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

func clientMaxTokens(req translate.ChatRequest) (int, bool) {
	for _, raw := range []json.RawMessage{req.MaxCompletionTokens, req.MaxTokens} {
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var n int
		if json.Unmarshal(raw, &n) == nil && n > 0 {
			return n, true
		}
		var text string
		if json.Unmarshal(raw, &text) == nil {
			if parsed, err := strconv.Atoi(strings.TrimSpace(text)); err == nil && parsed > 0 {
				return parsed, true
			}
		}
	}
	return 0, false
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
	default:
		// Pass-through: omit invents nothing; unknown values are dropped rather
		// than rewritten to the catalog default.
		return ""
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

// chatContentDeltaPayload is the cheap gate before the full streamChunk decode.
// Content/reasoning deltas without usage or a non-null finish_reason take a
// smaller typed struct (same idea as Zhipu / OpenAI stream tool-args).
func chatContentDeltaPayload(data string) bool {
	if strings.Contains(data, `"usage"`) {
		return false
	}
	return !strings.Contains(data, `"finish_reason":"`) && !strings.Contains(data, `"finish_reason": "`)
}

func chatPlainContentDelta(data string) (content, reasoning string, ok bool) {
	var chunk struct {
		Choices []struct {
			Delta struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return "", "", false
	}
	for _, choice := range chunk.Choices {
		content += choice.Delta.Content
		reasoning += choice.Delta.ReasoningContent
	}
	return content, reasoning, true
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
		if chatContentDeltaPayload(data) {
			if deltaContent, deltaReasoning, ok := chatPlainContentDelta(data); ok {
				content.WriteString(deltaContent)
				reasoning.WriteString(deltaReasoning)
				continue
			}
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
