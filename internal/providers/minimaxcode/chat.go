package minimaxcode

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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

func (c *Client) ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	upstream, model, level, err := c.doChat(ctx, accountID, req, true)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	// Anthropic client entry + Anthropic upstream: return Messages SSE as-is so
	// the gateway can native-relay (single hop). OpenAI/Responses clients still
	// get one Anthropic→OpenAI conversion here.
	if req.Protocol == translate.ClientProtocolAnthropic {
		if upstream.Header == nil {
			upstream.Header = http.Header{}
		}
		upstream.Header.Set(translate.HeaderStreamFormat, translate.StreamFormatAnthropic)
		if !strings.Contains(strings.ToLower(upstream.Header.Get("Content-Type")), "text/event-stream") {
			upstream.Header.Set("Content-Type", "text/event-stream")
		}
		return upstream, providers.ResolvedChat{ReasoningLevel: level}, nil
	}
	pr, pw := io.Pipe()
	go func() {
		defer upstream.Body.Close()
		defer pw.Close()
		if err := relayStream(pw, upstream.Body, model); err != nil {
			_ = pw.CloseWithError(err)
		}
	}()
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "Cache-Control": []string{"no-cache"}},
		Body:       pr,
		Request:    upstream.Request,
	}, providers.ResolvedChat{ReasoningLevel: level}, nil
}

func (c *Client) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	upstream, model, level, err := c.doChat(ctx, accountID, req, false)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	upstream = providers.CollectedBody(upstream, c.streamIdleTimeout)
	defer upstream.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(upstream.Body, 8<<20))
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	outcome, err := parseNonStream(raw, model)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	outcome.ReasoningLevel = level
	return outcome, nil
}

func (c *Client) doChat(ctx context.Context, accountID string, req translate.ChatRequest, stream bool) (*http.Response, string, string, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, "", "", err
	}
	models, err := c.Models(ctx, accountID)
	if err != nil {
		return nil, "", "", err
	}
	info, found := normalizedModelInfo(models, req.Model)
	if !found {
		return nil, "", "", &providers.Error{
			Kind:    accounts.KindModelNotAvailable,
			Status:  http.StatusNotFound,
			Message: fmt.Sprintf("minimaxcode model %q is not available", req.Model),
		}
	}
	model := info.NativeModel
	copyReq := req
	copyReq.Stream = stream
	body, err := buildChatBody(copyReq, model, info.Capabilities.MaxOutput)
	if err != nil {
		return nil, "", "", err
	}
	reasoningLevel := applyReasoning(body, copyReq, info.Capabilities)
	raw, _ := json.Marshal(body)
	endpoint := credential.agentBase() + messagesPath
	makeRequest := func(token string) (*http.Request, error) {
		reqHTTP, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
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
		return nil, "", "", err
	}
	httpReq, err := makeRequest(credential.AccessToken)
	if err != nil {
		return nil, "", "", err
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, "", "", &providers.Error{Kind: accounts.KindUnavailable, Status: http.StatusBadGateway, Message: err.Error()}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		// A plan/model entitlement is also reported as 403 by some Code
		// gateways. Refreshing the token cannot fix that, so classify before
		// spending a single-use refresh token.
		if Classify(resp.StatusCode, string(payload)).Kind == accounts.KindModelNotAvailable {
			return nil, "", "", newProviderError(resp.StatusCode, string(payload))
		}
		refreshed, refreshErr := c.forceRefresh(ctx, accountID, credential.AccessToken)
		if refreshErr != nil {
			return nil, "", "", refreshErr
		}
		httpReq, err = makeRequest(refreshed.AccessToken)
		if err != nil {
			return nil, "", "", err
		}
		resp, err = client.Do(httpReq)
		if err != nil {
			return nil, "", "", &providers.Error{Kind: accounts.KindUnavailable, Status: http.StatusBadGateway, Message: err.Error()}
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, "", "", newProviderError(resp.StatusCode, string(payload))
	}
	return resp, model, reasoningLevel, nil
}

func relayStream(dst io.Writer, src io.Reader, model string) error {
	decoder := newAnthropicDecoder()
	id := "chatcmpl-" + randomHex(12)
	created := time.Now().Unix()
	emit := func(delta map[string]any, finish any, usage map[string]any) error {
		choice := map[string]any{"index": 0, "delta": delta}
		if finish != nil && finish != "" {
			choice["finish_reason"] = finish
		}
		chunk := map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": []any{choice}}
		if usage != nil {
			chunk["usage"] = usage
		}
		raw, _ := json.Marshal(chunk)
		_, err := fmt.Fprintf(dst, "data: %s\n\n", raw)
		return err
	}
	finish := ""
	err := readAnthropicSSE(src, func(eventType, data string) (bool, error) {
		deltas, done, err := decoder.frame(eventType, data)
		if err != nil {
			return false, err
		}
		for _, delta := range deltas {
			out := map[string]any{}
			if delta.Content != "" {
				out["content"] = delta.Content
			}
			if delta.Reasoning != "" {
				out["reasoning_content"] = delta.Reasoning
			}
			if len(delta.ToolCalls) > 0 {
				calls := make([]any, 0, len(delta.ToolCalls))
				for _, call := range delta.ToolCalls {
					function := map[string]any{}
					if call.HasName {
						function["name"] = call.Name
					}
					if call.Arguments != "" {
						function["arguments"] = call.Arguments
					}
					entry := map[string]any{"index": call.Index, "type": "function", "function": function}
					if call.HasID {
						entry["id"] = call.ID
					}
					calls = append(calls, entry)
				}
				out["tool_calls"] = calls
			}
			if len(out) == 0 {
				out["role"] = "assistant"
			}
			if err := emit(out, nil, nil); err != nil {
				return false, err
			}
		}
		if done {
			// Pass-through: do not invent finish_reason "stop" when upstream omitted it.
			finish = decoder.finish
			return true, nil
		}
		return false, nil
	})
	if err != nil && err != io.EOF {
		return err
	}
	// Pass-through: do not invent finish_reason "stop" when upstream omitted it.
	if err := emit(map[string]any{}, finish, decoder.usageMap()); err != nil {
		return err
	}
	_, err = io.WriteString(dst, "data: [DONE]\n\n")
	return err
}

func parseNonStream(raw []byte, model string) (providers.ChatOutcome, error) {
	var payload struct {
		ID         string `json:"id"`
		Model      string `json:"model"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			ID       string          `json:"id"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
		} `json:"content"`
		Usage *struct {
			InputTokens          int `json:"input_tokens"`
			OutputTokens         int `json:"output_tokens"`
			CacheReadInputTokens int `json:"cache_read_input_tokens"`
			CacheCreationTokens  int `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return providers.ChatOutcome{}, err
	}
	outcome := providers.ChatOutcome{Model: first(model, payload.Model), FinishReason: stopReason(payload.StopReason)}
	var toolCalls []map[string]any
	for _, block := range payload.Content {
		switch block.Type {
		case "text":
			outcome.Content += block.Text
		case "thinking":
			outcome.Reasoning += block.Thinking
		case "tool_use":
			arguments := string(block.Input)
			if arguments == "" || arguments == "null" {
				arguments = "{}"
			}
			toolCalls = append(toolCalls, map[string]any{
				"id": block.ID, "type": "function",
				"function": map[string]any{"name": block.Name, "arguments": arguments},
			})
		}
	}
	if len(toolCalls) > 0 {
		encoded, _ := json.Marshal(toolCalls)
		outcome.ToolCalls = encoded
		outcome.FinishReason = "tool_calls"
	}
	if payload.Usage != nil {
		// Pass-through: only label usage.source when upstream actually sent usage.
		outcome.UsageSource = "upstream"
		outcome.PromptTokens = payload.Usage.InputTokens
		outcome.CompletionTokens = payload.Usage.OutputTokens
		if payload.Usage.CacheReadInputTokens > 0 {
			value := payload.Usage.CacheReadInputTokens
			outcome.CacheReadTokens = &value
		}
		if payload.Usage.CacheCreationTokens > 0 {
			value := payload.Usage.CacheCreationTokens
			outcome.CacheWriteTokens = &value
		}
	}
	return outcome, nil
}

// sessionHeader returns a stable MiniMax session id for one account + gateway
// conversation so prompt-cache prefixes stay warm across turns. Without a
// conversation key (one-shot probes) it falls back to a fresh UUID.
func sessionHeader(ctx context.Context, accountID string) string {
	if id := sessionIDFor(accountID, providers.ConversationFromContext(ctx)); id != "" {
		return id
	}
	return randomUUID()
}

// sessionIDFor derives X-Mavis-Session-Id the way Qoder keys COSY: one stable
// UUID per account+conversation. Minting a new id every request forces cache
// misses on repeated Claude Code / MiniMax Code prefixes.
func sessionIDFor(accountID, session string) string {
	session = strings.TrimSpace(session)
	if session == "" {
		return ""
	}
	owner := strings.TrimSpace(accountID)
	if owner == "" {
		owner = "anon"
	}
	sum := sha256.Sum256([]byte("minimaxcode-session|" + owner + "|" + session))
	raw := sum[:16]
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(raw)
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}

func randomUUID() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return fmt.Sprintf("%x-%x-%x-%x-%x", buf[:4], buf[4:6], buf[6:8], buf[8:10], buf[10:])
}

func randomHex(size int) string {
	buf := make([]byte, size)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}
