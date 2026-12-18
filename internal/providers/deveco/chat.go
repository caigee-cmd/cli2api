package deveco

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// chatRequestBundle is what a chat attempt needs once the credential, the
// model and the turn identity are resolved.
type chatRequestBundle struct {
	credential Credential
	account    accounts.Account
	model      string
	level      string
	identity   turnIdentity
	caps       providers.ModelCapabilities
}

// resolveChatCaps loads the model capabilities for this account (catalog first,
// static fallback second).
func (c *Client) resolveChatCaps(ctx context.Context, accountID, model string) providers.ModelCapabilities {
	if models, err := c.Models(ctx, accountID); err == nil {
		for _, info := range models {
			if strings.EqualFold(info.NativeModel, model) || strings.EqualFold(info.PublicModel, model) {
				return info.Capabilities
			}
		}
	}
	for _, seed := range staticModels {
		if strings.EqualFold(seed.ID, model) {
			capability := providers.ModelCapabilities{ContextWindow: seed.Context, MaxOutput: seed.Output, Tools: true, Images: seed.Images, Reasoning: seed.Reasoning}
			if seed.Reasoning {
				capability.ReasoningOptions = append([]string(nil), seed.Levels...)
				capability.ReasoningDefault = seed.Default
				capability.ReasoningWire = providers.ReasoningWireFlatEffort
			}
			return capability
		}
	}
	return providers.ModelCapabilities{Tools: true}
}

func (c *Client) prepareChat(ctx context.Context, accountID string, req translate.ChatRequest) (chatRequestBundle, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return chatRequestBundle{}, err
	}
	if err := c.realNameGate(ctx, accountID, credential); err != nil {
		return chatRequestBundle{}, err
	}
	account, err := c.store.Get(ctx, accountID)
	if err != nil {
		return chatRequestBundle{}, err
	}
	model := strings.TrimSpace(req.Model)
	model = strings.TrimPrefix(model, "deveco/")
	caps := c.resolveChatCaps(ctx, accountID, model)
	uid := strings.TrimSpace(credential.UserID)
	sessionID, chatID := sessionIdentityFor(uid, conversationKeyFrom(ctx))
	identity := turnIdentity{sessionID: sessionID, chatID: chatID, taskID: newTaskID()}
	return chatRequestBundle{credential: credential, account: account, model: model, identity: identity, caps: caps}, nil
}

// ChatStream posts one DevEco streaming chat request.
//
// The upstream URL is the streaming endpoint regardless of req.Stream: DevEco
// distinguishes streaming from non-streaming by URL, not by the body flag,
// and cli2api's adapters always take the stream path (ChatNonStream
// aggregates it).
func (c *Client) ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	bundle, err := c.prepareChat(ctx, accountID, req)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	obj, level, err := buildChatBody(req, bundle.model, bundle.caps)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	bundle.level = level
	return c.doSingleChat(ctx, accountID, bundle, obj)
}

// ChatNonStream forces the streaming endpoint and aggregates the SSE stream
// into a ChatOutcome.
func (c *Client) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	resp, resolved, err := c.ChatStream(ctx, accountID, req)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	defer resp.Body.Close()
	outcome, err := collectChatOutcome(resp.Body, req.Model)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	outcome.ReasoningLevel = resolved.ReasoningLevel
	return outcome, nil
}

// ChatStreamRaw is the NativeChatStreamer capability: it starts from the
// client's original chat body so unknown members survive, then applies the
// same DevEco normalizations. ErrUnsupported is returned when the raw body is
// not a JSON object so the executor falls back to ChatStream.
func (c *Client) ChatStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	var obj map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&obj); err != nil || obj == nil {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	bundle, err := c.prepareChat(ctx, accountID, req)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	model := strings.TrimSpace(options.Model)
	if model == "" {
		model = bundle.model
	}
	bundle.model = model
	if options.DropSystemPrompt {
		dropSystemMessages(obj)
	}
	for _, key := range gatewayOnlyFields {
		delete(obj, key)
	}
	obj["model"] = model
	obj["stream"] = true
	bundle.level = normalizeDevecoBody(obj, bundle.caps)
	return c.doSingleChat(ctx, accountID, bundle, obj)
}

func dropSystemMessages(obj map[string]any) {
	messages, ok := obj["messages"].([]any)
	if !ok {
		return
	}
	kept := make([]any, 0, len(messages))
	for _, item := range messages {
		if m, ok := item.(map[string]any); ok {
			role, _ := m["role"].(string)
			if strings.EqualFold(role, "system") || strings.EqualFold(role, "developer") {
				continue
			}
		}
		kept = append(kept, item)
	}
	obj["messages"] = kept
}

// doSingleChat runs the gate, the upstream call (with one 401 refresh retry),
// and wraps the returned body with the exitSessionQueue slot release.
func (c *Client) doSingleChat(ctx context.Context, accountID string, bundle chatRequestBundle, obj map[string]any) (*http.Response, providers.ResolvedChat, error) {
	payload, err := json.Marshal(obj)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	outcome, release := c.gate.acquire(ctx, accountID)
	if outcome == gateQueueFull {
		return nil, providers.ResolvedChat{}, &providers.Error{
			Kind: accounts.KindRateLimit, Status: http.StatusTooManyRequests,
			Code: providers.CodeUpstreamQueued, Message: "deveco queue is full; retry shortly",
		}
	}
	if outcome == gateAbandoned {
		return nil, providers.ResolvedChat{}, ctx.Err()
	}

	client, err := c.httpClientFor(ctx, bundle.account)
	if err != nil {
		release()
		return nil, providers.ResolvedChat{}, err
	}
	client.Timeout = 0

	build := func(cred Credential) (*http.Request, error) {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base()+chatPath, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		applyDevecoHeaders(httpReq.Header, cred.AccessToken, bundle.identity, cred.UserID, accountID)
		return httpReq, nil
	}
	httpReq, err := build(bundle.credential)
	if err != nil {
		release()
		return nil, providers.ResolvedChat{}, err
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		release()
		return nil, providers.ResolvedChat{}, err
	}
	// One refresh+retry on 401, same as the reference proxy.
	if resp.StatusCode == http.StatusUnauthorized {
		_ = resp.Body.Close()
		if refreshed, rerr := c.Refresh(ctx, accountID, bundle.credential); rerr == nil && refreshed.AccessToken != "" {
			bundle.credential = refreshed
			if httpReq2, berr := build(refreshed); berr == nil {
				if resp2, derr := client.Do(httpReq2); derr == nil {
					resp = resp2
				}
			}
		}
	}
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		release()
		classified := classifyDetailed(resp.StatusCode, string(raw))
		if perr := providerErrorFromClassified(classified); perr != nil {
			// Rewrite an overflow-shaped body into a client-recognizable error.
			if overflow := contextOverflowMessageFromBody(string(raw)); overflow != "" {
				return nil, providers.ResolvedChat{}, &providers.Error{
					Kind: accounts.KindInvalidRequest, Status: http.StatusBadRequest,
					Code: "context_length_exceeded", Message: overflow,
				}
			}
			return nil, providers.ResolvedChat{}, perr
		}
		return nil, providers.ResolvedChat{}, &providers.Error{Kind: accounts.KindUnavailable, Status: http.StatusBadGateway, Message: "deveco upstream error"}
	}
	resp.Body = wrapOverflowSSE(c.wrapExitQueue(resp.Body, accountID, bundle, release))
	return resp, providers.ResolvedChat{ReasoningLevel: bundle.level}, nil
}

// wrapExitQueue returns a body that releases the DevEco server-side turn slot
// (and the local gate) when the body is closed/eof'd.
func (c *Client) wrapExitQueue(body io.ReadCloser, accountID string, bundle chatRequestBundle, release func()) io.ReadCloser {
	return &exitQueueBody{ReadCloser: body, client: c, accountID: accountID, bundle: bundle, release: release}
}

type exitQueueBody struct {
	io.ReadCloser
	client    *Client
	accountID string
	bundle    chatRequestBundle
	release   func()
	once      bool
}

func (b *exitQueueBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.finish()
	}
	return n, err
}

func (b *exitQueueBody) Close() error {
	err := b.ReadCloser.Close()
	b.finish()
	return err
}

func (b *exitQueueBody) finish() {
	if b.once {
		return
	}
	b.once = true
	go func() {
		defer b.release()
		b.client.exitSessionQueue(context.Background(), b.accountID, b.bundle)
	}()
}

// exitSessionQueue POSTs the slot release for a finished turn, bounded by a
// 3s grace period with one retry. A wedged call never blocks the next turn.
func (c *Client) exitSessionQueue(ctx context.Context, accountID string, bundle chatRequestBundle) {
	url := c.base() + exitQueuePath + "?modelId=" + urlQueryEscape(bundle.model)
	deadline := time.Now().Add(exitQueueGrace)
	timeout := c.exitTimeout
	if timeout <= 0 {
		timeout = exitQueueTimeout
	}
	attempt := func() bool {
		reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, nil)
		if err != nil {
			return false
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Session-Id", bundle.identity.sessionID)
		req.Header.Set("Chat-Id", bundle.identity.chatID)
		req.Header.Set("x-deveco-session", bundle.identity.sessionID)
		req.Header.Set("x-deveco-task", bundle.identity.taskID)
		req.Header.Set("User-Agent", "deveco/"+clientVersion)
		if bundle.credential.AccessToken != "" {
			req.Header.Set("Authorization", "Bearer "+bundle.credential.AccessToken)
		}
		client, err := c.httpClient(ctx, accountID)
		if err != nil {
			return false
		}
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode < 300
	}
	if attempt() {
		return
	}
	if time.Now().After(deadline) {
		return
	}
	time.Sleep(exitQueueRetryDelay)
	_ = attempt()
}

func urlQueryEscape(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			out.WriteByte(c)
		} else {
			out.WriteByte('%')
			out.WriteByte(upperHex(c >> 4))
			out.WriteByte(upperHex(c & 0x0f))
		}
	}
	return out.String()
}

// collectChatOutcome aggregates an OpenAI chat-completions SSE stream into a
// ChatOutcome (content, reasoning, tool calls, usage, finish reason).
func collectChatOutcome(r io.Reader, model string) (providers.ChatOutcome, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxChatBody))
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	outcome := providers.ChatOutcome{Model: model}
	var content, reasoning, finish strings.Builder
	type toolCall struct {
		index int
		id    string
		name  string
		args  strings.Builder
	}
	tools := map[int]*toolCall{}
	order := []int{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		if overflowPayloadMaybe(data) {
			var payload map[string]any
			if json.Unmarshal([]byte(data), &payload) == nil {
				if normalized := normalizeContextOverflowPayload(payload); normalized != nil {
					return providers.ChatOutcome{}, &providers.Error{
						Kind: accounts.KindInvalidRequest, Status: http.StatusBadRequest,
						Code: "context_length_exceeded", Message: overflowMessage(payload),
					}
				}
			}
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil {
			continue
		}
		if chunk.Usage != nil && (chunk.Usage.PromptTokens > 0 || chunk.Usage.CompletionTokens > 0) {
			outcome.PromptTokens = chunk.Usage.PromptTokens
			outcome.CompletionTokens = chunk.Usage.CompletionTokens
			outcome.UsageSource = "upstream"
		}
		for _, choice := range chunk.Choices {
			content.WriteString(choice.Delta.Content)
			reasoning.WriteString(choice.Delta.ReasoningContent)
			for _, tc := range choice.Delta.ToolCalls {
				entry, ok := tools[tc.Index]
				if !ok {
					entry = &toolCall{index: tc.Index}
					tools[tc.Index] = entry
					order = append(order, tc.Index)
				}
				if tc.ID != "" {
					entry.id = tc.ID
				}
				if tc.Function.Name != "" {
					entry.name = tc.Function.Name
				}
				entry.args.WriteString(tc.Function.Arguments)
			}
			if choice.FinishReason != "" {
				finish.Reset()
				finish.WriteString(choice.FinishReason)
			}
		}
	}
	outcome.Content = content.String()
	outcome.Reasoning = reasoning.String()
	outcome.FinishReason = finish.String()
	if len(order) > 0 {
		list := make([]map[string]any, 0, len(order))
		for _, idx := range order {
			entry := tools[idx]
			list = append(list, map[string]any{
				"id": entry.id, "type": "function",
				"function": map[string]any{"name": entry.name, "arguments": entry.args.String()},
			})
		}
		outcome.ToolCalls, _ = json.Marshal(list)
		if outcome.FinishReason == "" {
			outcome.FinishReason = "tool_calls"
		}
	}
	return outcome, nil
}
