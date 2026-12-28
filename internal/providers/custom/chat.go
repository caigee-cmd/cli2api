package custom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/providers/openaicompat"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ChatStream sends the request to the account's endpoint and returns an
// OpenAI chat-completions SSE body. Anthropic and Responses upstreams are
// translated on the fly, so one gateway dialect reaches every client.
func (c *Client) ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	return c.chatStreamBody(ctx, accountID, req, nil, "")
}

// ChatStreamRaw relays the client's original OpenAI chat body when this account
// speaks the OpenAI wire. It replaces only model/stream, so unknown members and
// item order survive. Anthropic/Responses accounts return ErrUnsupported and
// the executor falls back to the shared translation path.
func (c *Client) ChatStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	protocol, _, err := resolveRoute(credential, req.Model)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if protocol != translate.UpstreamOpenAI {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	// PrepareChatBody applies invent-omit strips; doChat still rewrites
	// model/stream for the resolved upstream id.
	prepared, err := openaicompat.PrepareChatBodyWithCeiling(raw, "", true,
		providers.DeclaredOutputCeiling(c.capsFor(accountID, req.Model)))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	prepared = openaicompat.PrepareLive(ctx, prepared)
	return c.chatStreamBody(ctx, accountID, req, prepared, options.Model)
}

// ChatNonStreamRaw relays the client's original OpenAI chat body with
// stream=false and returns the upstream chat.completion JSON unchanged. This
// keeps logprobs, service_tier, provider usage members, and unknown choice
// fields that ChatOutcome does not model. Anthropic/Responses accounts return
// ErrUnsupported and fall back to the shared collector.
func (c *Client) ChatNonStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (json.RawMessage, providers.ResolvedChat, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	protocol, _, err := resolveRoute(credential, req.Model)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if protocol != translate.UpstreamOpenAI {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	prepared, err := openaicompat.PrepareChatBodyWithCeiling(raw, "", false,
		providers.DeclaredOutputCeiling(c.capsFor(accountID, req.Model)))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	prepared = openaicompat.PrepareLive(ctx, prepared)
	upstream, _, _, err := c.doChat(ctx, accountID, req, prepared, options.Model, false)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	upstream.Body = providers.NewIdleBody(upstream.Body, c.streamIdleTimeout)
	defer upstream.Body.Close()
	body, err := io.ReadAll(io.LimitReader(upstream.Body, 8<<20))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "event:") || strings.HasPrefix(trimmed, "data:") {
		return nil, providers.ResolvedChat{}, fmt.Errorf("custom OpenAI endpoint returned a stream for a non-stream request")
	}
	if len(trimmed) == 0 || !json.Valid([]byte(trimmed)) {
		return nil, providers.ResolvedChat{}, fmt.Errorf("custom OpenAI endpoint returned invalid JSON")
	}
	return json.RawMessage(body), providers.ResolvedChat{}, nil
}

// MessagesStreamRaw relays the client's original Anthropic Messages body when
// this account speaks the Anthropic wire. It preserves cache_control, metadata,
// server tools, and unknown content blocks; only model/stream and portable tool
// names are rewritten. Accounts on another wire return ErrUnsupported.
func (c *Client) MessagesStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	protocol, _, err := resolveRoute(credential, req.Model)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if protocol != translate.UpstreamAnthropic {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	upstream, _, _, err := c.doChat(ctx, accountID, req, raw, options.Model, true)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	upstream.Body = providers.NewIdleBody(upstream.Body, c.streamIdleTimeout)
	ctype := strings.ToLower(upstream.Header.Get("Content-Type"))
	if !strings.Contains(ctype, "text/event-stream") {
		body, readErr := io.ReadAll(io.LimitReader(upstream.Body, 8<<20))
		upstream.Body.Close()
		if readErr != nil {
			return nil, providers.ResolvedChat{}, readErr
		}
		sse, convertErr := translate.AnthropicJSONToSSE(body, req.Model)
		if convertErr != nil {
			return nil, providers.ResolvedChat{}, convertErr
		}
		upstream.Body = io.NopCloser(bytes.NewReader(sse))
		upstream.Header.Set("Content-Type", "text/event-stream")
		upstream.ContentLength = -1
	}
	return upstream, providers.ResolvedChat{}, nil
}

// MessagesNonStreamRaw returns the upstream Anthropic message JSON unchanged.
// The gateway only re-serializes error envelopes; successful bodies keep
// content blocks, cache usage, and stop reasons exactly as the provider sent.
func (c *Client) MessagesNonStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (json.RawMessage, providers.ResolvedChat, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	protocol, _, err := resolveRoute(credential, req.Model)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if protocol != translate.UpstreamAnthropic {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	upstream, _, _, err := c.doChat(ctx, accountID, req, raw, options.Model, false)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	upstream.Body = providers.NewIdleBody(upstream.Body, c.streamIdleTimeout)
	defer upstream.Body.Close()
	body, err := io.ReadAll(io.LimitReader(upstream.Body, 8<<20))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "event:") || strings.HasPrefix(trimmed, "data:") {
		return nil, providers.ResolvedChat{}, fmt.Errorf("custom Anthropic endpoint returned a stream for a non-stream request")
	}
	if len(trimmed) == 0 || !json.Valid([]byte(trimmed)) {
		return nil, providers.ResolvedChat{}, fmt.Errorf("custom Anthropic endpoint returned invalid JSON")
	}
	return json.RawMessage(body), providers.ResolvedChat{}, nil
}

func (c *Client) chatStreamBody(ctx context.Context, accountID string, req translate.ChatRequest, raw json.RawMessage, modelOverride string) (*http.Response, providers.ResolvedChat, error) {
	upstream, protocol, model, err := c.doChat(ctx, accountID, req, raw, modelOverride, true)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	// The head can arrive and the body then stall. Bound silence, not total
	// duration, so a long but progressing stream is unaffected.
	upstream.Body = providers.NewIdleBody(upstream.Body, c.streamIdleTimeout)
	if protocol == translate.UpstreamOpenAI {
		normalized, err := ensureChatSSE(upstream, model)
		if err != nil {
			upstream.Body.Close()
			return nil, providers.ResolvedChat{}, err
		}
		return normalized, providers.ResolvedChat{}, nil
	}
	// Anthropic client + Anthropic upstream: keep Messages SSE so gateway can
	// native-relay. Other client entries convert once to OpenAI chat deltas.
	if protocol == translate.UpstreamAnthropic && req.Protocol == translate.ClientProtocolAnthropic {
		if upstream.Header == nil {
			upstream.Header = http.Header{}
		}
		upstream.Header.Set(translate.HeaderStreamFormat, translate.StreamFormatAnthropic)
		return upstream, providers.ResolvedChat{}, nil
	}
	pr, pw := io.Pipe()
	go func() {
		defer upstream.Body.Close()
		defer pw.Close()
		if err := translate.RelayUpstreamStream(pw, upstream.Body, protocol, model); err != nil {
			_ = pw.CloseWithError(err)
		}
	}()
	return &http.Response{
		StatusCode:    http.StatusOK,
		Status:        "200 OK",
		Header:        http.Header{"Content-Type": []string{"text/event-stream"}, "Cache-Control": []string{"no-cache"}},
		Body:          pr,
		ContentLength: -1,
		Request:       upstream.Request,
	}, providers.ResolvedChat{}, nil
}

// ChatNonStream forces a stream and collects it, so usage and tool-call
// assembly share one path across all three upstream protocols.
func (c *Client) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	parent := ctx
	if parent == nil {
		parent = context.Background()
	}
	attemptCtx := parent
	cancel := func() {}
	if c.nonStreamTimeout > 0 {
		attemptCtx, cancel = context.WithTimeout(parent, c.nonStreamTimeout)
	}
	defer cancel()
	upstream, protocol, model, err := c.doChat(attemptCtx, accountID, req, nil, "", true)
	if err != nil {
		if attemptCtx.Err() == context.DeadlineExceeded && (parent == nil || parent.Err() == nil) {
			return providers.ChatOutcome{}, fmt.Errorf("%w: custom endpoint did not finish within %s", providers.ErrNonStreamTimeout, c.nonStreamTimeout)
		}
		return providers.ChatOutcome{}, err
	}
	upstream.Body = providers.NewIdleBody(upstream.Body, c.streamIdleTimeout)
	var reader io.Reader
	if protocol == translate.UpstreamOpenAI {
		normalized, err := ensureChatSSE(upstream, model)
		if err != nil {
			upstream.Body.Close()
			return providers.ChatOutcome{}, err
		}
		defer normalized.Body.Close()
		reader = normalized.Body
	} else {
		defer upstream.Body.Close()
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			if err := translate.RelayUpstreamStream(pw, upstream.Body, protocol, model); err != nil {
				_ = pw.CloseWithError(err)
			}
		}()
		defer pr.Close()
		reader = pr
	}
	outcome, err := collectChatSSE(reader, model)
	if err != nil {
		if attemptCtx.Err() == context.DeadlineExceeded && (parent == nil || parent.Err() == nil) {
			return providers.ChatOutcome{}, fmt.Errorf("%w: custom endpoint did not finish within %s", providers.ErrNonStreamTimeout, c.nonStreamTimeout)
		}
		return providers.ChatOutcome{}, err
	}
	return outcome, nil
}

func (c *Client) doChat(ctx context.Context, accountID string, req translate.ChatRequest, raw json.RawMessage, modelOverride string, stream bool) (*http.Response, translate.UpstreamProtocol, string, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, "", "", err
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		// The manual list is authoritative and never lands in c.catalogs, so a
		// single manual model is the real fallback; a fetched single-model
		// catalog covers the other path.
		if manual := NormalizeModels(credential.Models); len(manual) == 1 {
			model = manual[0]
		} else if known, ok := c.onlyModel(accountID); ok {
			model = known
		}
	}
	if model == "" {
		return nil, "", "", newProviderError(400, "custom model is required")
	}
	protocol, upstreamModel, err := resolveRoute(credential, model)
	if err != nil {
		return nil, "", "", err
	}
	if strings.TrimSpace(modelOverride) != "" {
		upstreamModel = modelOverride
	}
	var payload []byte
	if len(raw) > 0 {
		switch protocol {
		case translate.UpstreamOpenAI:
			payload, err = translate.RewriteOpenAIChatBody(raw, upstreamModel, stream)
		case translate.UpstreamAnthropic:
			var rewritten json.RawMessage
			rewritten, _, err = translate.RewriteAnthropicMessagesBody(raw, upstreamModel, stream)
			if err != nil {
				return nil, "", "", err
			}
			payload = []byte(rewritten)
		default:
			payload, err = translate.BuildUpstreamBody(protocol, req, upstreamModel)
		}
	} else {
		payload, err = translate.BuildUpstreamBody(protocol, req, upstreamModel)
	}
	if err != nil {
		return nil, "", "", err
	}
	base, err := credential.BaseURLValue()
	if err != nil {
		return nil, "", "", err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, joinEndpoint(base, endpointPath(protocol)), bytes.NewReader(payload))
	if err != nil {
		return nil, "", "", err
	}
	applyAuthHeaders(httpReq.Header, credential, protocol)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream, application/json")
	httpReq.Header.Set("User-Agent", UserAgent)
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, "", "", err
	}
	resp, err := providers.DoWithFirstByteTimeout(client, httpReq, c.firstByteTimeout)
	if err != nil {
		if errors.Is(err, providers.ErrFirstByteTimeout) {
			return nil, "", "", err
		}
		return nil, "", "", &providers.Error{Kind: accounts.KindUnavailable, Status: http.StatusBadGateway, Message: err.Error()}
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, "", "", newProviderError(resp.StatusCode, string(body))
	}
	return resp, protocol, upstreamModel, nil
}

// onlyModel covers a fetched catalog that holds exactly one model. Manual
// lists are handled in doChat from the credential, because Models() returns
// them without touching the cache.
func (c *Client) onlyModel(accountID string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.catalogs[accountID]
	if !ok || len(entry.models) != 1 {
		return "", false
	}
	return entry.models[0].NativeModel, true
}

func endpointPath(protocol translate.UpstreamProtocol) string {
	switch protocol {
	case translate.UpstreamAnthropic:
		return pathMessages
	case translate.UpstreamResponses:
		return pathResponses
	default:
		return pathChat
	}
}

// resolveRoute returns the wire and the upstream model id. An explicit
// protocol forwards the id untouched. In auto mode a prefix
// (anthropic/, responses/, openai/) picks the wire and is stripped, so one
// endpoint can mix dialects.
func resolveRoute(credential Credential, model string) (translate.UpstreamProtocol, string, error) {
	id := stripProviderPrefix(model)
	protocol, err := NormalizeProtocol(credential.Protocol)
	if err != nil {
		return "", "", err
	}
	if protocol == ProtocolAuto {
		lower := strings.ToLower(id)
		protocol = ProtocolOpenAI
		for _, prefix := range []string{ProtocolAnthropic, ProtocolResponses, ProtocolOpenAI} {
			if strings.HasPrefix(lower, prefix+"/") {
				protocol = prefix
				id = strings.TrimSpace(id[len(prefix)+1:])
				break
			}
		}
	}
	if strings.TrimSpace(id) == "" {
		return "", "", newProviderError(400, "custom model is required")
	}
	switch protocol {
	case ProtocolAnthropic:
		return translate.UpstreamAnthropic, id, nil
	case ProtocolResponses:
		return translate.UpstreamResponses, id, nil
	default:
		return translate.UpstreamOpenAI, id, nil
	}
}

func stripProviderPrefix(model string) string {
	trimmed := strings.TrimSpace(model)
	lower := strings.ToLower(trimmed)
	// Longer prefixes must be tested first: "custom/" would otherwise swallow
	// "custom/auto/" before it is ever reached.
	for _, prefix := range []string{"custom/auto/", "custom-api/", "custom/"} {
		if strings.HasPrefix(lower, prefix) {
			return strings.TrimSpace(trimmed[len(prefix):])
		}
	}
	// The executor strips the registered "custom/" pin before this adapter
	// runs, so "custom/auto/<wire>/<model>" arrives as "auto/<wire>/<model>".
	// "auto/" is a routing token, not part of the upstream model id.
	if strings.HasPrefix(lower, ProtocolAuto+"/") {
		return strings.TrimSpace(trimmed[len(ProtocolAuto)+1:])
	}
	return trimmed
}

func applyAuthHeaders(header http.Header, credential Credential, protocol translate.UpstreamProtocol) {
	key := strings.TrimSpace(credential.APIKey)
	if key == "" {
		return
	}
	header.Set("Authorization", "Bearer "+key)
	if protocol == translate.UpstreamAnthropic {
		header.Set(headerAPIKey, key)
		header.Set(headerAnthropicVersion, anthropicVersion)
	}
}

// ensureChatSSE turns a non-streaming Chat Completions JSON body into the SSE
// dialect the gateway relays. An upstream event stream is returned as-is.
func ensureChatSSE(resp *http.Response, model string) (*http.Response, error) {
	if resp == nil {
		return nil, newProviderError(502, "custom upstream returned no response")
	}
	ctype := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ctype, "text/event-stream") {
		return resp, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "data:") {
		resp.Body = io.NopCloser(strings.NewReader(trimmed + "\n"))
		resp.Header.Set("Content-Type", "text/event-stream")
		return resp, nil
	}
	sse, err := jsonCompletionToSSE(raw, model)
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(sse))
	resp.Header.Set("Content-Type", "text/event-stream")
	resp.ContentLength = -1
	return resp, nil
}
