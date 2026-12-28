package kiro

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/stream"
	"github.com/caigee-cmd/cli2api/internal/core/transport"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
	"github.com/google/uuid"
)

// Store is the persistence surface. The adapter never imports internal/store.
type Store interface {
	Get(ctx context.Context, id string) (accounts.Account, error)
	LoadCredentialPayload(ctx context.Context, accountID string) (string, []byte, error)
	SaveCredentialPayload(ctx context.Context, accountID, format string, payload []byte) error
	Observe(ctx context.Context, id, remoteUID, status, lastError, lastKind string) error
	// SetCredentialAuthType records whether the stored credential came from a
	// browser sign-in or a pasted key. A store that does not implement it still
	// keeps the credential; the account card falls back to its default label.
	SetCredentialAuthType(ctx context.Context, accountID, authType string) error
}

// SecretReader is optional. Missing it means no global proxy.
type SecretReader interface {
	GetSecret(context.Context, string) (string, bool, error)
}

// Client calls Kiro CreateResponse for one stored credential.
type Client struct {
	store Store
	http  *http.Client

	mu     sync.Mutex
	models map[string][]providers.ModelInfo
	logins map[string]*loginState

	// cache estimates prompt-cache reads and writes Kiro does not report.
	// A nil cache (tests build Client directly) estimates nothing.
	cache *promptCache
	// streamIdleTimeout bounds silence while ChatNonStream collects the
	// streamed chat response. Zero resolves CLI2API_STREAM_IDLE_MS at use time.
	streamIdleTimeout time.Duration
}

func NewClient(store Store) *Client {
	return &Client{
		store: store,
		// Redirects must not become SSRF: a 302 to link-local would otherwise
		// be followed and treated as a successful upstream body.
		http: providers.NewHTTPClientWithRedirect(0, func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}),
		cache:             newPromptCache(),
		streamIdleTimeout: providers.ResolveStreamIdleTimeout(),
	}
}

func (c *Client) Adapter() providers.Adapter {
	return providers.Adapter{
		ID:              "kiro",
		Credential:      credentialCodec{},
		Login:           c,
		Chat:            c,
		Models:          c,
		Classifier:      classifier{},
		ImportExport:    importer{store: c.store},
		Prober:          c,
		Overage:         c,
		UpstreamDialect: providers.DialectPrivate,
		// Kiro derives token counts locally when upstream omits them; its
		// streamUsage() emits explicit source "provider" only for stated counts.
		LocalUsageEstimate: true,
	}
}

type credentialCodec struct{}

func (credentialCodec) Validate(payload []byte) error { return ValidateCredential(payload) }
func (credentialCodec) Format() string                { return CredentialFormat }

func (credentialCodec) SplitImport(payload []byte) ([][]byte, error) {
	return splitCredentialImport(payload)
}

func (credentialCodec) PrepareImport(payload []byte) (providers.CredentialImport, error) {
	chunks, err := splitCredentialImport(payload)
	if err != nil {
		return providers.CredentialImport{}, err
	}
	if len(chunks) != 1 {
		return providers.CredentialImport{}, fmt.Errorf("kiro credential package has %d accounts", len(chunks))
	}
	return prepareCredentialImport(chunks[0])
}

func prepareCredentialImport(payload []byte) (providers.CredentialImport, error) {
	if err := ValidateCredential(payload); err != nil {
		return providers.CredentialImport{}, err
	}
	cred, err := DecodeCredential(payload)
	if err != nil {
		return providers.CredentialImport{}, err
	}
	encoded, err := cred.Encode()
	if err != nil {
		return providers.CredentialImport{}, err
	}
	return providers.CredentialImport{
		Payload: encoded, Ready: cred.Ready(),
		Region: cred.importRegion(credentialStatesRegion(payload)),
		Name:   cred.importName(),
	}, nil
}

type classifier struct{}

func (classifier) Classify(status int, body string) providers.ClassifiedError {
	return Classify(status, body)
}

type importer struct{ store Store }

func (importer) ValidateImport(payload []byte) error { return ValidateCredential(payload) }

func (i importer) Export(ctx context.Context, accountID string) (map[string]any, error) {
	_, payload, err := i.store.LoadCredentialPayload(ctx, accountID)
	if err != nil {
		return nil, err
	}
	cred, err := DecodeCredential(payload)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"format": CredentialFormat, "auth_method": cred.AuthMethod, "region": cred.Region,
		"email": cred.Email, "profile_arn": cred.ProfileArn,
	}, nil
}

func (c *Client) credential(ctx context.Context, accountID string) (Credential, error) {
	_, payload, err := c.store.LoadCredentialPayload(ctx, accountID)
	if err != nil {
		return Credential{}, err
	}
	cred, err := DecodeCredential(payload)
	if err != nil {
		return Credential{}, err
	}
	if !cred.Ready() && !cred.needsRefresh() {
		return cred, fmt.Errorf("kiro credential incomplete")
	}
	return c.refreshCredential(ctx, accountID, cred)
}

func (c *Client) httpClient(ctx context.Context, accountID string) (*http.Client, error) {
	raw, err := c.proxyFor(ctx, accountID)
	if err != nil {
		return nil, err
	}
	client, err := transport.Default().ClientWithBase(c.http, raw)
	if err != nil {
		return nil, err
	}
	return providers.ApplyCloudDialGuard(client), nil
}

func (c *Client) proxyFor(ctx context.Context, accountID string) (string, error) {
	if c.store == nil {
		return "", nil
	}
	if strings.TrimSpace(accountID) != "" {
		account, err := c.store.Get(ctx, accountID)
		if err != nil {
			return "", err
		}
		if value := strings.TrimSpace(account.ProxyURL); value != "" {
			return value, nil
		}
	}
	reader, ok := c.store.(SecretReader)
	if !ok {
		return "", nil
	}
	value, found, err := reader.GetSecret(ctx, "proxy_url")
	if err != nil || !found {
		return "", err
	}
	return strings.TrimSpace(value), nil
}

// Probe refreshes the credential when it is due. Readiness does not depend on
// the model catalog.
func (c *Client) Probe(ctx context.Context, accountID string) (providers.AccountHealth, error) {
	cred, err := c.credential(ctx, accountID)
	if err != nil {
		return providers.AccountHealth{LastError: err.Error()}, nil
	}
	uid := firstNonEmpty(cred.UserID, cred.Email, cred.ProfileArn)
	_ = c.store.Observe(ctx, accountID, uid, "ready", "", "")
	return providers.AccountHealth{Ready: true, Hot: true, UID: uid}, nil
}

func (c *Client) Models(ctx context.Context, accountID string) ([]providers.ModelInfo, error) {
	cred, err := c.credential(ctx, accountID)
	if err != nil {
		if cached := c.cachedModels(accountID); len(cached) > 0 {
			return cached, nil
		}
		return nil, err
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		if cached := c.cachedModels(accountID); len(cached) > 0 {
			return cached, nil
		}
		return nil, err
	}
	// Profile resolution and model listing are both version-gated REST calls.
	_ = waitForIDEVersion(ctx, client)
	cred, err = c.ensureProfileArn(ctx, accountID, client, cred)
	if err != nil {
		return nil, err
	}
	models, err := c.listModels(ctx, client, cred)
	if err != nil {
		if cached := c.cachedModels(accountID); len(cached) > 0 {
			return cached, nil
		}
		return nil, err
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("kiro model list is empty")
	}
	c.mu.Lock()
	if c.models == nil {
		c.models = make(map[string][]providers.ModelInfo)
	}
	c.models[accountID] = append([]providers.ModelInfo(nil), models...)
	c.mu.Unlock()
	return models, nil
}

func (c *Client) cachedModels(accountID string) []providers.ModelInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	models := c.models[accountID]
	if len(models) == 0 {
		return nil
	}
	return append([]providers.ModelInfo(nil), models...)
}

func (c *Client) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	resp, resolved, err := c.ChatStream(ctx, accountID, req)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	resp = providers.CollectedBody(resp, c.streamIdleTimeout)
	defer resp.Body.Close()
	return collectOutcome(resp.Body, resolved.ReasoningLevel)
}

func (c *Client) ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	if req.Protocol != "anthropic_messages" {
		return nil, providers.ResolvedChat{}, fmt.Errorf("kiro supports only the Anthropic Messages API")
	}
	// web_search_* is attached by default on /v1/messages. Drop it and continue.
	// Any other server tool is a property of this request, so reject it without
	// cooling or failing over the account.
	req = omitUnsupportedServerTools(req)
	if len(req.AnthropicServerTools) > 0 {
		return nil, providers.ResolvedChat{}, unsupportedServerToolsError(req.AnthropicServerTools)
	}
	model := resolveModel(req.Model)
	if model == "" {
		return nil, providers.ResolvedChat{}, fmt.Errorf("kiro model required")
	}
	cred, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	// Resolve the current stable fingerprint before any gated REST call.
	_ = waitForIDEVersion(ctx, client)
	cred, err = c.ensureProfileArn(ctx, accountID, client, cred)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	caps := providers.ModelCapabilities{}
	models := c.cachedModels(accountID)
	for _, info := range models {
		if strings.EqualFold(info.NativeModel, model) || strings.EqualFold(info.PublicModel, model) {
			caps = info.Capabilities
			break
		}
	}
	payload, err := buildConversation(req, cred, model)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	payload.MaxOutputTokens = providers.ResolveMaxOutputTokens(req, caps.MaxOutput, 0)
	resolved := providers.ResolvedChat{ReasoningLevel: payload.Level}
	cache := c.cache.begin(accountID, payload)
	if c.useResponses(ctx, accountID, cred) {
		body, err := c.postResponses(ctx, client, cred, payload)
		if err != nil {
			return nil, providers.ResolvedChat{}, err
		}
		return writeOpenAIStream(body, model, payload.clientNames(), armMarkupFilter(payload.Tools), cache), resolved, nil
	}
	body, kind, err := c.postLegacy(ctx, client, accountID, cred, payload)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if kind == streamResponses {
		return writeOpenAIStream(body, model, payload.clientNames(), armMarkupFilter(payload.Tools), cache), resolved, nil
	}
	return writeEventStream(body, model, payload.clientNames(), armMarkupFilter(payload.Tools), cache), resolved, nil
}

func (c *Client) postResponses(ctx context.Context, client *http.Client, cred Credential, payload conversation) (io.ReadCloser, error) {
	includeReasoning := payload.replaysReasoning()
	narrated := false
	for attempt := 0; attempt < 3; attempt++ {
		body, err := json.Marshal(payload.responsesBody(includeReasoning))
		if err != nil {
			return nil, err
		}
		endpoint := chatBaseFor(cred) + "/v1/responses"
		resp, raw, err := c.postOnce(ctx, client, endpoint, body, func(req *http.Request) {
			applyResponsesHeaders(req, cred, attempt+1)
		})
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 300 {
			return resp.Body, nil
		}
		resp.Body.Close()
		noteVersionGate(client, string(raw))
		// A signature Kiro does not accept fails every later turn. Retry once
		// with the thinking kept as text, which is how the legacy path sends it.
		if includeReasoning && badRequest(resp.StatusCode) {
			includeReasoning = false
			continue
		}
		// Structured tool history Kiro rejects fails before any stream output, so
		// one retry with the calls narrated as text cannot duplicate a reply.
		if !narrated && badRequest(resp.StatusCode) && flattenToolHistory(&payload) {
			narrated = true
			continue
		}
		return nil, newProviderError(resp.StatusCode, string(raw))
	}
	return nil, fmt.Errorf("kiro responses request failed")
}

func badRequest(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusUnprocessableEntity
}

type streamKind int

const (
	streamLegacy streamKind = iota
	streamResponses
)

func (c *Client) postLegacy(ctx context.Context, client *http.Client, accountID string, cred Credential, payload conversation) (io.ReadCloser, streamKind, error) {
	endpoints := legacyEndpoints(cred)
	var last error
	narrated := false
	authRetried := false
	for _, endpoint := range endpoints {
		body := payload.legacyBody(endpoint.Origin, cred.isAPIKey())
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		for attempt := 1; attempt <= legacyAttempts; attempt++ {
			resp, raw, err := c.postOnce(ctx, client, endpoint.URL, encoded, func(req *http.Request) {
				applyLegacyHeaders(req, cred, endpoint, attempt)
			})
			if err != nil {
				if ctx.Err() != nil {
					return nil, 0, ctx.Err()
				}
				last = err
				break
			}
			if resp.StatusCode < 300 {
				return resp.Body, streamLegacy, nil
			}
			resp.Body.Close()
			noteVersionGate(client, string(raw))
			last = newProviderError(resp.StatusCode, string(raw))
			// One 400 from structured tool history is retried on this same
			// endpoint with the calls narrated. Recursing would repeat the
			// rejection on every legacy host.
			if !narrated && badRequest(resp.StatusCode) && flattenToolHistory(&payload) {
				narrated = true
				body = payload.legacyBody(endpoint.Origin, cred.isAPIKey())
				if encoded, err = json.Marshal(body); err != nil {
					return nil, 0, err
				}
				retry, retryRaw, retryErr := c.postOnce(ctx, client, endpoint.URL, encoded, func(req *http.Request) {
					applyLegacyHeaders(req, cred, endpoint, attempt)
				})
				if retryErr != nil {
					return nil, 0, retryErr
				}
				if retry.StatusCode < 300 {
					return retry.Body, streamLegacy, nil
				}
				retry.Body.Close()
				last = newProviderError(retry.StatusCode, string(retryRaw))
				break
			}
			if resp.StatusCode == http.StatusTooManyRequests && strings.Contains(strings.ToLower(string(raw)), "user_request_rate_exceeded") {
				if c.recheckResponses(ctx, accountID, cred) {
					body, err := c.postResponses(ctx, client, cred, payload)
					return body, streamResponses, err
				}
			}
			if (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) &&
				!authRetried && !cred.isAPIKey() && strings.TrimSpace(cred.RefreshToken) != "" {
				authRetried = true
				fresh, refreshErr := c.forceRefresh(ctx, accountID, cred.AccessToken)
				if refreshErr == nil {
					cred = fresh
					body = payload.legacyBody(endpoint.Origin, cred.isAPIKey())
					if encoded, err = json.Marshal(body); err != nil {
						return nil, 0, err
					}
					attempt--
					continue
				}
			}
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusPaymentRequired {
				return nil, 0, last
			}
			break
		}
	}
	if last == nil {
		last = fmt.Errorf("kiro upstream request failed")
	}
	return nil, 0, last
}

func (c *Client) postOnce(ctx context.Context, client *http.Client, endpoint string, body []byte, headers func(*http.Request)) (*http.Response, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	headers(req)
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamErrorBytes))
		return resp, raw, nil
	}
	return resp, nil, nil
}

func applyLegacyHeaders(req *http.Request, cred Credential, endpoint legacyEndpoint, attempt int) {
	host := ""
	if req.URL != nil {
		host = req.URL.Host
	}
	if token := cred.bearer(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	applyTokenType(req, cred)
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", sdkUserAgent(cred, "codewhispererstreaming", StreamingSDKVersion, "m/E"))
	req.Header.Set("x-amz-user-agent", amzUserAgent(cred, StreamingSDKVersion))
	if endpoint.AmzTarget != "" {
		req.Header.Set("X-Amz-Target", endpoint.AmzTarget)
	}
	if endpoint.JSON10 {
		req.Header.Set("Content-Type", "application/x-amz-json-1.0")
		req.Header.Set("x-amzn-codewhisperer-optout", "false")
	} else {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-amzn-kiro-agent-mode", AgentMode)
		req.Header.Set("x-amzn-codewhisperer-optout", "true")
	}
	req.Header.Set("Amz-Sdk-Request", fmt.Sprintf("attempt=%d; max=%d", attempt, legacyAttempts))
	req.Header.Set("Amz-Sdk-Invocation-Id", uuid.New().String())
	if host != "" {
		req.Host = host
	}
}

// writeEventStream reads a generateAssistantResponse body and writes the same
// OpenAI chunks CreateResponse produces.
func writeEventStream(body io.ReadCloser, model string, names map[string]string, filter *markupFilter, cache *cacheTurn) *http.Response {
	pr, pw := io.Pipe()
	go func() {
		defer body.Close()
		defer pw.Close()
		writeConsumed(pw, model, eventStreamSource(body), names, filter, cache)
	}()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       pr,
	}
}

func collectOutcome(body io.Reader, level string) (providers.ChatOutcome, error) {
	scanner, release := stream.NewScanner(body, maxResponsesSSELine)
	defer release()
	var content, reasoning strings.Builder
	type call struct {
		id, name, args string
	}
	var calls []call
	// Pass-through: do not invent finish_reason "stop" when upstream omitted it.
	finish := ""
	var prompt, completion int
	var cacheRead, cacheWrite *int
	var credits float64
	sawCredits := false
	source := ""
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					ToolCalls        []struct {
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage struct {
				PromptTokens     int      `json:"prompt_tokens"`
				CompletionTokens int      `json:"completion_tokens"`
				CacheReadTokens  *int     `json:"cache_read_tokens"`
				CacheWriteTokens *int     `json:"cache_write_tokens"`
				Credits          *float64 `json:"credits"`
				Source           string   `json:"source"`
			} `json:"usage"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return providers.ChatOutcome{}, err
		}
		if chunk.Error.Message != "" {
			return providers.ChatOutcome{}, newProviderError(502, chunk.Error.Message)
		}
		if chunk.Usage.PromptTokens > 0 || chunk.Usage.CompletionTokens > 0 || chunk.Usage.Credits != nil {
			prompt, completion = chunk.Usage.PromptTokens, chunk.Usage.CompletionTokens
			source = chunk.Usage.Source
			cacheRead, cacheWrite = chunk.Usage.CacheReadTokens, chunk.Usage.CacheWriteTokens
			if chunk.Usage.Credits != nil {
				credits, sawCredits = *chunk.Usage.Credits, true
			}
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		choice := chunk.Choices[0]
		content.WriteString(choice.Delta.Content)
		reasoning.WriteString(choice.Delta.ReasoningContent)
		if choice.FinishReason != "" {
			finish = choice.FinishReason
		}
		for _, tool := range choice.Delta.ToolCalls {
			calls = append(calls, call{id: tool.ID, name: tool.Function.Name, args: tool.Function.Arguments})
		}
	}
	if err := scanner.Err(); err != nil {
		return providers.ChatOutcome{}, err
	}
	outcome := providers.ChatOutcome{
		Content: content.String(), Reasoning: reasoning.String(), FinishReason: finish,
		PromptTokens: prompt, CompletionTokens: completion, ReasoningLevel: level,
		UsageSource: source, CacheReadTokens: cacheRead, CacheWriteTokens: cacheWrite,
	}
	if sawCredits {
		value := credits
		outcome.Credits = &value
	}
	if len(calls) > 0 {
		raw := make([]map[string]any, 0, len(calls))
		for _, tool := range calls {
			if tool.name == "" {
				continue
			}
			raw = append(raw, map[string]any{"id": tool.id, "type": "function", "function": map[string]any{"name": tool.name, "arguments": tool.args}})
		}
		encoded, err := json.Marshal(raw)
		if err != nil {
			return providers.ChatOutcome{}, err
		}
		outcome.ToolCalls = encoded
	}
	return outcome, nil
}
