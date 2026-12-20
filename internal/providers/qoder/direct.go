package qoder

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/stream"
	"github.com/caigee-cmd/cli2api/internal/core/transport"
	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/providers/qoder/qauth"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// Direct talks to the Qoder chat gateway from this process. It does not load
// the CLI bundle. When an in-process Bridge is available (PAT-backed account),
// it resolves credentials and fresh session tokens from the Bridge; legacy
// accounts without a PAT fall back to the stored CLI user_blob.
type accountProxyLookup interface {
	Get(ctx context.Context, id string) (accounts.Account, error)
	GetSecret(ctx context.Context, name string) (string, bool, error)
}

type Direct struct {
	store    CredentialStore
	region   func(ctx context.Context, accountID string) (string, error)
	bridgeOf func(ctx context.Context, accountID string) (*Bridge, error)
	http     *http.Client
	now      func() time.Time
	// ttfb bounds how long ChatStream waits for the upstream response head
	// and, after a 200, for the first meaningful SSE data line
	// (ensureMeaningfulUpstream). Zero falls back to defaultFirstByteTimeout.
	ttfb time.Duration
	// idle bounds silence between SSE chunks while ChatNonStream collects the
	// forced-SSE response body. Zero resolves CLI2API_STREAM_IDLE_MS.
	idle time.Duration
	// guard is the optional per-account traffic limiter (default off).
	guard *trafficGuard
	// proxyStore applies Effective account/global proxy on chat egress via
	// core/transport.Factory.
	proxyStore accountProxyLookup
}

func NewDirect(store CredentialStore, region func(context.Context, string) (string, error)) *Direct {
	d := &Direct{
		store:  store,
		region: region,
		// Match checkin: redirects must not become SSRF or smuggle Cosy-* headers
		// across hosts (Go strips Authorization on host change, not Cosy headers).
		http: providers.NewHTTPClientWithRedirect(0, func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}),
		now:   time.Now,
		ttfb:  resolveFirstByteTimeout(),
		idle:  providers.ResolveStreamIdleTimeout(),
		guard: newTrafficGuard(trafficGuardConfigFromEnv()),
	}
	if ps, ok := any(store).(accountProxyLookup); ok {
		d.proxyStore = ps
	}
	return d
}

func (d *Direct) SetBridgeResolver(fn func(ctx context.Context, accountID string) (*Bridge, error)) {
	if d == nil {
		return
	}
	d.bridgeOf = fn
}

func (d *Direct) SetHTTP(client *http.Client) {
	if d == nil || client == nil {
		return
	}
	d.http = client
}

func (d *Direct) httpClient(ctx context.Context, accountID string) (*http.Client, error) {
	var (
		client *http.Client
		err    error
	)
	if d.proxyStore == nil {
		client, err = transport.Default().ClientWithBase(d.http, "")
	} else {
		account, getErr := d.proxyStore.Get(ctx, accountID)
		if getErr != nil {
			return nil, getErr
		}
		global := ""
		if value, found, secErr := d.proxyStore.GetSecret(ctx, "proxy_url"); secErr != nil {
			return nil, fmt.Errorf("load global proxy setting: %w", secErr)
		} else if found {
			global = strings.TrimSpace(value)
		}
		raw := transport.EffectiveProxy(account.ProxyURL, global)
		client, err = transport.Default().ClientWithBase(d.http, raw)
	}
	if err != nil {
		return nil, err
	}
	return providers.ApplyCloudDialGuard(client), nil
}

type directPrepared struct {
	request *http.Request
	model   string
	level   string
	allowed map[string]struct{}
}

func (d *Direct) prepare(ctx context.Context, accountID string, req translate.ChatRequest) (directPrepared, error) {
	if d == nil {
		return directPrepared{}, fmt.Errorf("qoder direct client is not configured")
	}
	var user CLIUser
	var session *Session
	var region string
	var err error
	var catalogOf func(context.Context) ([]map[string]any, error)

	// 1. In-process Bridge path: when the account has a stored PAT, the Bridge
	// manages the session lifecycle (fresh securityOauthToken + refreshToken)
	// and stable machine identity.
	if d.bridgeOf != nil {
		if b, bridgeErr := d.bridgeOf(ctx, accountID); bridgeErr == nil {
			catalogOf = b.RoutingCatalog
			if err := b.EnsureFreshSession(ctx); err != nil {
				return directPrepared{}, fmt.Errorf("qoder ensure fresh session: %w", err)
			}
			ident := b.currentIdentity()
			if ident != nil {
				user = CLIUser{
					Name:               ident.Name,
					UID:                ident.UID,
					Aid:                ident.Aid,
					YxUID:              ident.YxUID,
					OrganizationID:     ident.OrganizationID,
					OrganizationName:   ident.OrganizationName,
					UserType:           ident.UserType,
					SecurityOauthToken: ident.SecurityOauthToken,
					RefreshToken:       ident.RefreshToken,
				}
				session, err = NewSession(user)
				if err != nil {
					return directPrepared{}, err
				}
				session.MachineID = b.MachineID()
				session.MachineToken = b.MachineToken()
				session.MachineType = b.MachineType()
				if b.Region != nil && b.Region.Name != "" {
					region = b.Region.Name
				}
			}
		}
	}

	// 2. Legacy fallback: account has no PAT, load encrypted CLI user blob.
	if session == nil {
		if d.store == nil {
			return directPrepared{}, fmt.Errorf("qoder direct client is not configured")
		}
		credential, err := d.store.LoadCredential(ctx, accountID)
		if err != nil {
			return directPrepared{}, err
		}
		user, err = DecryptCLIUser(credential.UserBlob, credential.MachineID)
		if err != nil {
			return directPrepared{}, err
		}
		session, err = NewSession(user)
		if err != nil {
			return directPrepared{}, err
		}
	}

	if region == "" {
		region = "global"
		if d.region != nil {
			region, err = d.region(ctx, accountID)
			if err != nil {
				return directPrepared{}, err
			}
		}
	}
	var entry map[string]any
	if catalogOf != nil {
		req, entry, err = resolveCatalogModel(ctx, catalogOf, req)
		if err != nil {
			return directPrepared{}, err
		}
	}
	plain := BuildPlainChatBody(req, d.now())
	// The gateway discounts a repeated prefix only inside one session. A fresh
	// session_id on every call splits one chat into one-shot sessions, so pin it
	// to the account and the gateway session. request_id stays per call.
	if sessionID := sessionIDFor(accountID, user.uid(), providers.ConversationFromContext(ctx)); sessionID != "" {
		plain["session_id"] = sessionID
	}
	applyCatalogEntry(plain, req, entry)
	if user.UserType != "" {
		plain["aliyun_user_type"] = user.UserType
	}
	model, _ := plain["model_config"].(map[string]any)
	modelKey, _ := model["key"].(string)
	body, err := json.Marshal(plain)
	if err != nil {
		return directPrepared{}, err
	}
	endpoint := chatEndpoint(region)
	encoded := EncodeBody(body)
	headers, err := session.Sign(encoded, endpoint, d.now())
	if err != nil {
		return directPrepared{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(encoded))
	if err != nil {
		return directPrepared{}, err
	}
	for key, value := range headers {
		httpReq.Header.Set(key, value)
	}
	if modelKey != "" {
		httpReq.Header.Set("X-Model-Key", modelKey)
		httpReq.Header.Set("X-Model-Source", "system")
	}
	return directPrepared{allowed: allowedToolNames(req.Tools), request: httpReq, model: modelKey, level: resolvedReasoningLevel(req)}, nil
}

func (d *Direct) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	var last error
	for attempt := 0; attempt < 2; attempt++ {
		outcome, err := d.chatNonStreamOnce(ctx, accountID, req)
		if err == nil {
			return outcome, nil
		}
		last = err
		if !isImageConversionTimeoutErr(err) || attempt == 1 {
			return providers.ChatOutcome{}, err
		}
		// hub cdd95ef: one same-account bounded retry; no rotation/cooldown.
	}
	return providers.ChatOutcome{}, last
}

func (d *Direct) chatNonStreamOnce(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	refreshed := false
	for {
		prepared, err := d.prepare(ctx, accountID, req)
		if err != nil {
			return providers.ChatOutcome{}, err
		}
		release, err := d.guard.acquire(ctx, accountID)
		if err != nil {
			return providers.ChatOutcome{}, err
		}
		// The upstream always answers as SSE even for buffered callers, so the
		// response head arrives fast in the healthy case. Without this deadline a
		// black-holed gateway connection (accepted, never answered, no FIN/RST)
		// hangs until the kernel TCP retransmission timeout (~170s observed) and
		// the executor never gets a chance to fail over.
		client, err := d.httpClient(ctx, accountID)
		if err != nil {
			release()
			return providers.ChatOutcome{}, err
		}
		resp, err := doWithFirstByteTimeout(client, prepared.request, d.ttfb)
		if err != nil {
			release()
			return providers.ChatOutcome{}, err
		}
		resp = providers.CollectedBody(resp, d.idle)
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		release()
		if err != nil {
			return providers.ChatOutcome{}, err
		}
		if resp.StatusCode < 300 {
			outcome, err := outcomeFromUpstreamSSE(prepared.model, raw, prepared.allowed)
			if err != nil {
				return providers.ChatOutcome{}, err
			}
			outcome.ReasoningLevel = prepared.level
			return outcome, nil
		}
		if (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) &&
			!refreshed && d.forceRefreshBridge(ctx, accountID) {
			refreshed = true
			continue
		}
		return providers.ChatOutcome{}, upstreamStatusError(resp.StatusCode, raw)
	}
}

func (d *Direct) ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	var last error
	for attempt := 0; attempt < 2; attempt++ {
		resp, resolved, err := d.chatStreamOnce(ctx, accountID, req)
		if err == nil {
			return resp, resolved, nil
		}
		last = err
		if !isImageConversionTimeoutErr(err) || attempt == 1 {
			return nil, providers.ResolvedChat{}, err
		}
	}
	return nil, providers.ResolvedChat{}, last
}

func (d *Direct) chatStreamOnce(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	refreshed := false
	for {
		prepared, err := d.prepare(ctx, accountID, req)
		if err != nil {
			return nil, providers.ResolvedChat{}, err
		}
		release, err := d.guard.acquire(ctx, accountID)
		if err != nil {
			return nil, providers.ResolvedChat{}, err
		}
		client, err := d.httpClient(ctx, accountID)
		if err != nil {
			release()
			return nil, providers.ResolvedChat{}, err
		}
		resp, err := doWithFirstByteTimeout(client, prepared.request, d.ttfb)
		if err != nil {
			release()
			return nil, providers.ResolvedChat{}, err
		}
		if resp.StatusCode >= 300 {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			release()
			if (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) &&
				!refreshed && d.forceRefreshBridge(ctx, accountID) {
				refreshed = true
				continue
			}
			return nil, providers.ResolvedChat{}, upstreamStatusError(resp.StatusCode, raw)
		}
		resp.Body = releaseOnClose{ReadCloser: resp.Body, release: release}
		guarded, err := ensureMeaningfulUpstream(resp, d.ttfb)
		if err != nil {
			// ensureMeaningfulUpstream closes the body on failure; no client bytes
			// have been written yet, so the executor can still fail over.
			release()
			return nil, providers.ResolvedChat{}, err
		}
		if detail := peekUpstreamErrorDetail(guarded); isImageConversionTimeoutMessage(detail) {
			_ = guarded.Body.Close()
			release()
			return nil, providers.ResolvedChat{}, imageConversionTimeoutError(detail)
		}
		return rewriteUpstreamSSE(guarded, prepared.model, prepared.allowed), providers.ResolvedChat{ReasoningLevel: prepared.level}, nil
	}
}

// forceRefreshBridge rotates a PAT-backed session after a 401/403 before any
// client bytes were produced. Legacy CLI-blob accounts have no Bridge and
// return false so the original auth error surfaces.
func (d *Direct) forceRefreshBridge(ctx context.Context, accountID string) bool {
	if d == nil || d.bridgeOf == nil {
		return false
	}
	b, err := d.bridgeOf(ctx, accountID)
	if err != nil || b == nil {
		return false
	}
	if b.Region != nil && b.Region.NeedsOpenAPIToken {
		b.invalidateOpenAPIBearer()
	}
	return b.ForceRefresh(ctx) == nil
}

// defaultQueueRetryAfter is used when a 10605 queue rejection carries no
// retryAfterSeconds hint.
const defaultQueueRetryAfter = 5 * time.Second

// clientVersionTooLowMessage explains Qoder's HTTP 430 hard gate.
const clientVersionTooLowMessage = "client version too low (HTTP 430): Qoder requires a newer client version; upgrade cli2api. This is not an account or network problem."

func upstreamStatusError(status int, body []byte) error {
	message := strings.TrimSpace(string(body))
	if message == "" {
		message = fmt.Sprintf("qoder upstream status %d", status)
	}
	// 10605 is model-level queueing, not an account fault (qoder2api-hub
	// 6b7f65b / 67aa3ce): no cooldown, no dead mark, no failover (which would
	// rebind the session to another account); surface Retry-After instead.
	if busy := qauth.ParseBusyEnvelope(status, body); busy != nil {
		retry := busy.RetryAfter
		if retry <= 0 {
			retry = defaultQueueRetryAfter
		}
		return &providers.Error{
			Kind: accounts.KindRateLimit, Status: http.StatusTooManyRequests,
			Code: providers.CodeUpstreamQueued, RetryAfter: retry,
			Message: "qoder upstream queued (10605): " + busy.Message,
		}
	}
	if status == qauth.StatusClientVersionTooLow {
		return &providers.Error{
			Kind: accounts.KindUnavailable, Status: http.StatusBadGateway,
			Code: providers.CodeClientVersionTooLow, Message: clientVersionTooLowMessage,
		}
	}
	if isImageConversionTimeoutMessage(message) {
		return imageConversionTimeoutError(message)
	}
	kind := accounts.KindUnavailable
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		kind = accounts.KindAuth
	case http.StatusTooManyRequests:
		kind = accounts.KindRateLimit
	case http.StatusBadRequest:
		kind = accounts.KindInvalidRequest
	}
	return &providers.Error{Kind: kind, Status: status, Message: message}
}

// emptyUpstreamError mirrors the worker path's upstream_empty classification.
// The executor cools the account down and fails over instead of relaying a
// spec-invalid completion (no content, no finish_reason) that strict OpenAI
// clients reject with "Stream ended without finish_reason".
func emptyUpstreamError() error {
	return &providers.Error{
		Kind:    accounts.KindUnavailable,
		Status:  http.StatusBadGateway,
		Code:    "upstream_empty",
		Message: "upstream returned empty content (possible context overflow / silent reject)",
	}
}

// ensureMeaningfulUpstream peeks the upstream SSE body before anything is
// relayed to the client. Qoder's gateway sometimes answers 200 with heartbeat
// frames only (no content, no finish_reason, no usage, no error) and closes
// the stream; relaying that verbatim produced a spec-invalid empty
// completion. Peek before the first client byte so the failure can still be
// classified and retried on another account. On success the buffered bytes
// are replayed ahead of the remaining body, preserving real-time streaming.
//
// timeout bounds how long to wait for a meaningful data line after the
// response head arrives. Zero falls back to defaultFirstByteTimeout so the
// bound matches QODER_STREAM_TTFB_MS / Direct.ttfb. A stuck heartbeat-only
// upstream closes the body and returns emptyUpstreamError so the executor
// can fail over instead of hanging forever (doWithFirstByteTimeout only
// covers headers).
func ensureMeaningfulUpstream(resp *http.Response, timeout time.Duration) (*http.Response, error) {
	if resp == nil || resp.Body == nil {
		return nil, emptyUpstreamError()
	}
	if timeout <= 0 {
		timeout = defaultFirstByteTimeout
	}

	// Close at most once: the timeout timer and the read-error path both need
	// to finish the body, but cancelOnCloseBody.Close is not concurrency-safe.
	// Success stops the timer before returning the live peeked body; if the
	// closer already won the race, treat it as emptyUpstreamError rather than
	// handing the caller a half-closed stream.
	var closeOnce sync.Once
	closeBody := func() {
		closeOnce.Do(func() { _ = resp.Body.Close() })
	}

	var expired atomic.Bool
	timer := time.AfterFunc(timeout, func() {
		expired.Store(true)
		closeBody()
	})
	stopTimer := func() { _ = timer.Stop() }

	br := bufio.NewReader(resp.Body)
	var pending bytes.Buffer
	for {
		line, readErr := br.ReadString('\n')
		if line != "" {
			pending.WriteString(line)
			if data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:"); ok && meaningfulDataLine(strings.TrimSpace(data)) {
				stopTimer()
				if expired.Load() {
					closeBody()
					return nil, emptyUpstreamError()
				}
				resp.Body = peekedBody{Reader: io.MultiReader(&pending, br), Closer: resp.Body}
				return resp, nil
			}
		}
		if readErr != nil {
			stopTimer()
			closeBody()
			if expired.Load() {
				return nil, emptyUpstreamError()
			}
			if errors.Is(readErr, io.EOF) {
				return nil, emptyUpstreamError()
			}
			return nil, &providers.Error{
				Kind:    accounts.KindUnavailable,
				Status:  http.StatusBadGateway,
				Code:    "upstream_stream_interrupted",
				Message: readErr.Error(),
			}
		}
	}
}

// peekedBody keeps the original body's Close wired to the upstream response
// while prepending the peeked bytes.
type peekedBody struct {
	io.Reader
	io.Closer
}

// meaningfulDataLine reports whether a single upstream SSE data line carries
// any payload a relayed completion needs: content, reasoning, tool calls, a
// terminal finish_reason, usage, or an error. Heartbeat and empty-delta
// frames are not meaningful.
func meaningfulDataLine(payload string) bool {
	if payload == "" || payload == "[DONE]" {
		return false
	}
	var outer map[string]any
	if json.Unmarshal([]byte(payload), &outer) != nil {
		return false
	}
	body := outer
	if nested, ok := outer["body"]; ok {
		switch typed := nested.(type) {
		case string:
			var inner map[string]any
			if json.Unmarshal([]byte(typed), &inner) == nil {
				body = inner
			}
		case map[string]any:
			body = typed
		}
	}
	frame := frameFromBody(body, nil)
	return frame.content != "" || frame.reasoning != "" || len(frame.tools) > 0 || frame.finish != "" || frame.usage != nil || frame.errText != ""
}

// BuildPlainChatBody is the plaintext agent_chat_generation document. The
// gateway expects this shape before Encode=1; it is not the OpenAI body the
// worker used to accept.
func BuildPlainChatBody(req translate.ChatRequest, now time.Time) map[string]any {
	if now.IsZero() {
		now = time.Now()
	}
	var systemParts []string
	messages := make([]map[string]any, 0, len(req.Messages))
	for _, message := range req.Messages {
		text := strings.TrimSpace(translate.ContentToString(message.Content))
		if message.Role == "system" || message.Role == "developer" {
			if text != "" {
				systemParts = append(systemParts, text)
			}
			continue
		}
		item := map[string]any{"role": message.Role, "content": normalizeMessageContent(message)}
		if parts := upstreamContents(message.Role, message.Content); parts != nil {
			item["contents"] = parts
		}
		if message.Name != "" {
			item["name"] = message.Name
		}
		if message.ToolCallID != "" {
			item["tool_call_id"] = message.ToolCallID
		}
		if message.ReasoningContent != "" {
			item["reasoning_content"] = message.ReasoningContent
		}
		if len(message.ToolCalls) > 0 {
			item["tool_calls"] = json.RawMessage(message.ToolCalls)
		}
		messages = append(messages, item)
	}
	systemText := strings.Join(systemParts, "\n\n")
	if systemText != "" {
		messages = append([]map[string]any{{"role": "system", "content": systemText}}, messages...)
	}
	if len(messages) == 0 {
		messages = []map[string]any{{
			"role":     "user",
			"content":  "ping",
			"contents": upstreamContents("user", "ping"),
		}}
	}
	ensureCacheMarker(messages)
	modelKey := strings.TrimSpace(req.Model)
	if modelKey == "" {
		// Protocol: COSY model_config.key / business.model_key reject empty.
		modelKey = "auto"
		policy.LogInvent("qoder", "model", "protocol_required", "auto")
	}
	// protocol required: COSY rejects omit of parameters.max_tokens.
	maxTokens := 32000
	if n, ok := rawNumber(req.MaxCompletionTokens); ok && n > 0 {
		maxTokens = n
	} else if n, ok := rawNumber(req.MaxTokens); ok && n > 0 {
		maxTokens = n
	} else {
		policy.LogInvent("qoder", "max_tokens", "protocol_required", "32000")
	}
	parameters := map[string]any{"max_tokens": maxTokens}
	copyRaw(parameters, "temperature", req.Temperature)
	copyRaw(parameters, "top_p", req.TopP)
	copyRaw(parameters, "stop", req.Stop)
	copyRaw(parameters, "response_format", req.ResponseFormat)
	copyRaw(parameters, "reasoning_effort", req.ReasoningEffort)
	copyRaw(parameters, "reasoning_budget_tokens", req.ReasoningBudgetTokens)
	// Qoder's in-process chat client must not send a context-window switch in
	// `parameters`: the gateway rejects `contextWindow`/`context_length` there
	// with a context-length error. The selected window is carried by
	// `model_config.max_input_tokens` instead (already set above from
	// req.MaxInputTokens), so no window field is added to `parameters`.
	copyRaw(parameters, "tool_choice", req.ToolChoice)
	if req.ParallelToolCalls != nil {
		parameters["parallel_tool_calls"] = *req.ParallelToolCalls
	}
	level := resolvedReasoningLevel(req)
	reasoning := level != "" && level != "none" && !providers.RequestsDisabledThinking(req)
	// enable_thinking must stay aligned with chat_context.extra.modelConfig
	// is_reasoning and top-level model_config.is_reasoning. A mismatch makes
	// the gateway answer without a reasoning_content stream.
	parameters["enable_thinking"] = reasoning
	// protocol required: COSY model_config.max_input_tokens; client MaxInputTokens wins.
	maxInput := 180000
	if n, ok := rawNumber(req.MaxInputTokens); ok && n > 0 {
		maxInput = n
	} else {
		policy.LogInvent("qoder", "max_input_tokens", "protocol_required", "180000")
	}
	prompt := latestUserPrompt(messages)
	name := "chat"
	if prompt != "" {
		name = prompt
	}
	if len(name) > 40 {
		name = name[:40]
	}
	imageURLs := collectChatImageURLs(req.Messages)
	return map[string]any{
		"request_id":     newID(),
		"request_set_id": newID(),
		"chat_record_id": newID(),
		"session_id":     newID(),
		"stream":         true,
		"chat_task":      "FREE_INPUT",
		// chat_context mirrors the reference Qoder client (and the working
		// Qoder-2API-Go): the gateway resolves the thinking channel and the routed
		// model from chat_context.extra.modelConfig. An empty extra block makes
		// the gateway answer without a reasoning_content stream even when the
		// top-level model_config.is_reasoning and parameters.enable_thinking are
		// set, so both copies must carry the model key and reasoning flag.
		"chat_context": map[string]any{
			"text":     map[string]any{"type": "text", "text": prompt},
			"features": []any{},
			"extra": map[string]any{
				"modelConfig":     map[string]any{"key": modelKey, "is_reasoning": reasoning},
				"originalContent": map[string]any{"type": "text", "text": prompt},
			},
			"chatPrompt": "",
			"imageUrls":  imageURLs,
		},
		"is_reply":         false,
		"is_retry":         false,
		"source":           1,
		"version":          "3",
		"agent_id":         "agent_common",
		"task_id":          "common",
		"session_type":     "qodercli",
		"aliyun_user_type": "",
		// Pass-through: is_vl is a catalog capability. Omit here rather than
		// inventing true for every model; applyCatalogEntry fills when known.
		"model_config": map[string]any{
			"key": modelKey, "display_name": modelKey, "model": "", "format": "openai",
			"is_reasoning": reasoning, "api_key": "", "url": "",
			"source": "system", "max_input_tokens": maxInput,
		},
		"custom_model": nil,
		"system":       systemText,
		"messages":     messages,
		"tools":        rawOrEmpty(req.Tools),
		"parameters":   parameters,
		"business": map[string]any{
			"product": "cli", "version": COSYVersion, "type": "agent",
			// model_key is what the gateway attributes the charge to. Without
			// it, models that have no model_config fallback (kmodel_latest and
			// later) are billed as auto. qodercli 1.1.96 always sends it.
			"model_key": modelKey,
			"id":        newID(), "name": name, "begin_at": now.UnixMilli(), "stage": "start",
		},
	}
}

// collectChatImageURLs gathers image_url parts from the request messages so
// chat_context.imageUrls stays in sync with the multimodal contents the
// official client sends alongside content.
func collectChatImageURLs(messages []translate.ChatMessage) any {
	urls := make([]any, 0)
	seen := make(map[string]bool)
	for _, message := range messages {
		appendImageURLsFromContent(&urls, seen, message.Content)
	}
	if len(urls) == 0 {
		return nil
	}
	return urls
}

func appendImageURLsFromContent(urls *[]any, seen map[string]bool, content any) {
	parts, ok := content.([]any)
	if !ok {
		return
	}
	for _, raw := range parts {
		part, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := part["type"].(string)
		if typ != "image_url" && typ != "input_image" && typ != "image" {
			continue
		}
		url := ""
		switch image := part["image_url"].(type) {
		case string:
			url = strings.TrimSpace(image)
		case map[string]any:
			url, _ = image["url"].(string)
			url = strings.TrimSpace(url)
		}
		if url == "" {
			if direct, _ := part["url"].(string); strings.TrimSpace(direct) != "" {
				url = strings.TrimSpace(direct)
			}
		}
		if url == "" || seen[url] {
			continue
		}
		seen[url] = true
		*urls = append(*urls, url)
	}
}

// latestUserPrompt returns the most recent user message's text, which the
// reference client duplicates into chat_context.text and
// chat_context.extra.originalContent. Empty when no user turn carries text.
func latestUserPrompt(messages []map[string]any) string {
	for i := len(messages) - 1; i >= 0; i-- {
		role, _ := messages[i]["role"].(string)
		if role != "user" {
			continue
		}
		if text := strings.TrimSpace(translate.ContentToString(messages[i]["content"])); text != "" {
			return text
		}
	}
	return ""
}

// normalizeMessageContent replaces a nil content on a message that carries
// tool_calls with an empty string.
//
// The gateway pairs each role:"tool" message with the tool_calls of the
// assistant turn ahead of it, and it only registers that pairing when the
// assistant message's `content` is a string. A JSON null — what OpenAI clients
// send for an assistant turn that is pure tool calls — leaves the call
// unregistered, and the following role:"tool" message is then rejected with
//
//	messages with role "tool" must be a response to a preceeding message
//	with "tool_calls"
//
// An empty string is accepted and pairs correctly. Only messages with
// tool_calls are rewritten; every other content shape passes through
// untouched.
func normalizeMessageContent(message translate.ChatMessage) any {
	if len(message.ToolCalls) > 0 && message.Content == nil {
		return ""
	}
	return message.Content
}

// upstreamContents mirrors a message's content into the `contents` part array
// the official client sends alongside `content`. Prompt-cache markers ride on
// these parts, so a message without a contents array can never carry one.
// Shape follows the reference converter: text-ish parts become {type,text},
// image parts become {type,image_url}. Unknown parts degrade to a short text
// marker instead of vanishing silently.
func upstreamContents(role string, content any) []any {
	if role == "tool" {
		return nil
	}
	switch value := content.(type) {
	case string:
		if value == "" {
			return nil
		}
		return []any{map[string]any{"type": "text", "text": value}}
	case []any:
		parts := make([]any, 0, len(value))
		for _, raw := range value {
			if part, ok := upstreamContentPart(raw); ok {
				parts = append(parts, part)
			}
		}
		if len(parts) == 0 {
			return nil
		}
		return parts
	}
	return nil
}

func upstreamContentPart(raw any) (map[string]any, bool) {
	switch part := raw.(type) {
	case string:
		return map[string]any{"type": "text", "text": part}, true
	case map[string]any:
		switch partType, _ := part["type"].(string); partType {
		case "text", "input_text", "output_text":
			text, _ := part["text"].(string)
			if text == "" {
				text, _ = part["content"].(string)
			}
			return map[string]any{"type": "text", "text": text}, true
		case "image_url", "input_image", "image":
			if mapped := upstreamImagePart(part); mapped != nil {
				return mapped, true
			}
		case "file", "input_file", "document":
			// COSY has no file part wire; keep a visible marker so the model
			// still sees that an attachment existed instead of a silent drop.
			name := firstNonEmptyString(
				stringFromAny(part["filename"]),
				stringFromAny(part["name"]),
				stringFromAny(part["file_id"]),
				stringFromAny(part["id"]),
				partType,
			)
			return map[string]any{"type": "text", "text": "[attached file: " + name + "]"}, true
		case "":
			// Typeless maps sometimes carry plain text or image_url.
			if text, _ := part["text"].(string); text != "" {
				return map[string]any{"type": "text", "text": text}, true
			}
			if mapped := upstreamImagePart(part); mapped != nil {
				return mapped, true
			}
		default:
			if text, _ := part["text"].(string); strings.TrimSpace(text) != "" {
				return map[string]any{"type": "text", "text": text}, true
			}
			return map[string]any{"type": "text", "text": "[unsupported part: " + partType + "]"}, true
		}
	}
	return nil, false
}

func upstreamImagePart(part map[string]any) map[string]any {
	switch image := part["image_url"].(type) {
	case string:
		if image == "" {
			break
		}
		return map[string]any{"type": "image_url", "image_url": map[string]any{"url": image}}
	case map[string]any:
		if url, _ := image["url"].(string); url != "" {
			return map[string]any{"type": "image_url", "image_url": image}
		}
	}
	if url, _ := part["url"].(string); strings.TrimSpace(url) != "" {
		return map[string]any{"type": "image_url", "image_url": map[string]any{"url": strings.TrimSpace(url)}}
	}
	if source, ok := part["source"].(map[string]any); ok {
		if url, _ := source["url"].(string); strings.TrimSpace(url) != "" {
			return map[string]any{"type": "image_url", "image_url": map[string]any{"url": strings.TrimSpace(url)}}
		}
		if data, _ := source["data"].(string); strings.TrimSpace(data) != "" {
			media, _ := source["media_type"].(string)
			if media == "" {
				media = "image/png"
			}
			return map[string]any{"type": "image_url", "image_url": map[string]any{
				"url": "data:" + media + ";base64," + strings.TrimSpace(data),
			}}
		}
	}
	return nil
}

func stringFromAny(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	default:
		return ""
	}
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// ensureCacheMarker applies the official client's prompt-cache contract: the
// request carries exactly one ephemeral cache_control marker, on the last
// cacheable part of the last non-tool message. The gateway discounts prefix
// tokens only when the request carries the marker — without one the CN
// gateway bills the whole context at uncached rates on every call, even when
// the prefix repeats turn over turn.
func ensureCacheMarker(messages []map[string]any) {
	for _, message := range messages {
		for _, part := range contentParts(message) {
			if _, marked := part["cache_control"]; marked {
				return
			}
		}
	}
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if role, _ := message["role"].(string); role == "tool" {
			continue
		}
		parts := contentParts(message)
		for j := len(parts) - 1; j >= 0; j-- {
			switch partType, _ := parts[j]["type"].(string); partType {
			case "text", "image_url":
				parts[j]["cache_control"] = map[string]any{"type": "ephemeral"}
				return
			}
		}
	}
}

func contentParts(message map[string]any) []map[string]any {
	raw, ok := message["contents"].([]any)
	if !ok {
		return nil
	}
	parts := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if part, ok := item.(map[string]any); ok {
			parts = append(parts, part)
		}
	}
	return parts
}

func rawNumber(raw json.RawMessage) (int, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var n int
	if json.Unmarshal(raw, &n) != nil {
		return 0, false
	}
	return n, true
}

func copyRaw(dst map[string]any, key string, raw json.RawMessage) {
	if len(bytes.TrimSpace(raw)) == 0 || string(raw) == "null" {
		return
	}
	dst[key] = json.RawMessage(raw)
}

func rawOrEmpty(raw json.RawMessage) any {
	if len(bytes.TrimSpace(raw)) == 0 {
		return []any{}
	}
	return json.RawMessage(raw)
}

func newID() string {
	id, err := randomUUID()
	if err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	return id
}

// sessionIDFor derives the session_id the official client reuses for one
// account and one chat. The gateway keys its prompt cache on that id, so a
// new one on every request bills the repeated prefix at the uncached rate.
// session is the gateway affinity key from ConversationFromContext (client
// header/conversation id, or the default ContentSessionSeed when omitted).
// An empty session has no stable id and returns empty, leaving the per-request
// id BuildPlainChatBody minted. The uid namespaces the id so two accounts
// never share a session even when their session keys collide.
func sessionIDFor(accountID, uid, session string) string {
	session = strings.TrimSpace(session)
	if session == "" {
		return ""
	}
	owner := strings.TrimSpace(uid)
	if owner == "" {
		owner = strings.TrimSpace(accountID)
	}
	sum := sha256.Sum256([]byte("qoder-session|" + owner + "|" + session))
	raw := sum[:16]
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(raw)
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}

type upstreamFrame struct {
	content    string
	reasoning  string
	tools      json.RawMessage
	finish     string
	usage      json.RawMessage
	errText    string
	errStatus  int
	errKind    string
	busyCode   string
	retryAfter time.Duration
}

// busyFromSSEBody detects Qoder's model-level queue/admission rejection
// (business code 10605) carried inside an HTTP 200 SSE data frame. The gateway
// wraps the busy envelope in a "code":"403", "message":"<nested JSON>" shape
// that has no "error" key, so upstreamError() alone cannot see it — without
// this the stream looks empty and is misreported as upstream_empty (context
// overflow / silent reject). Recognizing it here lets the executor surface a
// 429 with the upstream retry hint instead of cooling and failing over the
// account for a model-level queue that is not an account fault.
func busyFromSSEBody(body map[string]any) *providers.Error {
	if len(body) == 0 {
		return nil
	}
	// Fast path: the frame already exposes the busy code at the top level.
	// Fall back to searching the nested "message" JSON string, which is how
	// the observed 200+SSE frame is shaped.
	if busyCode := codeString(body["code"]); busyCode == qauth.QoderBusyCode {
		return busyErrorFromMessage(messageString(body), time.Duration(0))
	}
	if message := messageString(body); message != "" {
		return busyErrorFromMessage(message, time.Duration(0))
	}
	return nil
}

// codeString normalizes a JSON code that may be a string or an integer.
func codeString(raw any) string {
	switch v := raw.(type) {
	case string:
		return v
	case float64:
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10)
		}
	}
	return ""
}

func messageString(body map[string]any) string {
	message, _ := body["message"].(string)
	return strings.TrimSpace(message)
}

// busyErrorFromMessage walks a (possibly doubly nested) JSON message looking
// for the 10605 busy code, and extracts retryAfterSeconds wherever it appears.
func busyErrorFromMessage(message string, fallbackRetry time.Duration) *providers.Error {
	for depth := 0; depth < 4 && message != ""; depth++ {
		trimmed := strings.TrimSpace(message)
		if !strings.HasPrefix(trimmed, "{") {
			break
		}
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) != nil {
			break
		}
		if codeString(obj["code"]) == qauth.QoderBusyCode {
			subCode, _ := obj["subCode"].(string)
			if subCode == "" {
				subCode, _ = obj["sub_code"].(string)
			}
			retry := retryAfterFromBusyObject(obj)
			if retry <= 0 {
				retry = fallbackRetry
			}
			if retry <= 0 {
				retry = defaultQueueRetryAfter
			}
			detail := messageString(obj)
			if detail == "" {
				detail = subCode
			}
			return &providers.Error{
				Kind:       accounts.KindRateLimit,
				Status:     http.StatusTooManyRequests,
				Code:       providers.CodeUpstreamQueued,
				RetryAfter: retry,
				Message:    "qoder upstream queued (10605): " + truncateBusyDetail(detail),
			}
		}
		// Descend into the nested message string for the next layer.
		message = messageString(obj)
	}
	return nil
}

// retryAfterFromBusyObject finds retryAfterSeconds in obj or in its nested
// "message" JSON string.
func retryAfterFromBusyObject(obj map[string]any) time.Duration {
	if raw, ok := obj["retryAfterSeconds"]; ok {
		switch v := raw.(type) {
		case float64:
			if v > 0 {
				return time.Duration(v) * time.Second
			}
		case string:
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				return time.Duration(n) * time.Second
			}
		}
	}
	if nested := messageString(obj); nested != "" {
		var inner map[string]any
		if json.Unmarshal([]byte(nested), &inner) == nil {
			if raw, ok := inner["retryAfterSeconds"]; ok {
				switch v := raw.(type) {
				case float64:
					if v > 0 {
						return time.Duration(v) * time.Second
					}
				case string:
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						return time.Duration(n) * time.Second
					}
				}
			}
		}
	}
	return 0
}

func busyErrorToFrame(frame *upstreamFrame, busy *providers.Error) {
	frame.busyCode = busy.Code
	frame.retryAfter = busy.RetryAfter
	frame.errText = busy.Message
	frame.errStatus = busy.Status
	frame.errKind = busy.Kind
}

// truncateBusyDetail caps the upstream-provided busy detail echoed to clients.
func truncateBusyDetail(s string) string {
	const maxRunes = 512
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

func outcomeFromUpstreamSSE(model string, raw []byte, names ...map[string]struct{}) (providers.ChatOutcome, error) {
	frame, err := collectUpstream(bytes.NewReader(raw), names...)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	if frame.errText != "" && frame.content == "" && frame.reasoning == "" && len(frame.tools) == 0 {
		if isImageConversionTimeoutMessage(frame.errText) {
			return providers.ChatOutcome{}, imageConversionTimeoutError(frame.errText)
		}
		kind := frame.errKind
		if kind == "" {
			kind = accounts.KindUnavailable
		}
		status := frame.errStatus
		if status == 0 {
			status = http.StatusBadGateway
		}
		return providers.ChatOutcome{}, &providers.Error{
			Kind: kind, Status: status, Message: frame.errText,
			Code: frame.busyCode, RetryAfter: frame.retryAfter,
		}
	}
	// Guard against the same empty-stream failure mode as the streaming path:
	// an upstream body without content, reasoning, tool calls, a terminal
	// finish_reason, or an error frame is a silent upstream reject, not a
	// completed (empty) answer.
	if frame.finish == "" && frame.content == "" && frame.reasoning == "" && len(frame.tools) == 0 {
		return providers.ChatOutcome{}, emptyUpstreamError()
	}
	out := providers.ChatOutcome{
		Model:        model,
		Content:      frame.content,
		Reasoning:    frame.reasoning,
		ToolCalls:    frame.tools,
		FinishReason: frame.finish,
	}
	if out.FinishReason == "" && len(out.ToolCalls) > 0 {
		out.FinishReason = "tool_calls"
	}
	// Pass-through: do not invent finish_reason "stop" when upstream omitted it.
	applyUsage(&out, frame.usage)
	return out, nil
}

func applyUsage(out *providers.ChatOutcome, raw json.RawMessage) {
	if len(raw) == 0 {
		// Pass-through: omit usage.source rather than inventing "estimate".
		return
	}
	var usage struct {
		PromptTokens         int      `json:"prompt_tokens"`
		CompletionTokens     int      `json:"completion_tokens"`
		CacheReadTokens      *int     `json:"cache_read_tokens"`
		CacheWriteTokens     *int     `json:"cache_write_tokens"`
		PromptCacheHitTokens *int     `json:"prompt_cache_hit_tokens"`
		Credits              *float64 `json:"credits"`
		PromptDetails        struct {
			CachedTokens *int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	}
	if json.Unmarshal(raw, &usage) != nil {
		// Pass-through: unparseable usage stays sourceless rather than "estimate".
		return
	}
	out.UsageSource = "upstream"
	out.PromptTokens = usage.PromptTokens
	out.CompletionTokens = usage.CompletionTokens
	cacheRead := usage.CacheReadTokens
	if cacheRead == nil {
		cacheRead = usage.PromptDetails.CachedTokens
	}
	if cacheRead == nil {
		cacheRead = usage.PromptCacheHitTokens
	}
	out.CacheReadTokens = cacheRead
	out.CacheWriteTokens = usage.CacheWriteTokens
	out.Credits = usage.Credits
}

func collectUpstream(r io.Reader, names ...map[string]struct{}) (upstreamFrame, error) {
	var allowed map[string]struct{}
	if len(names) > 0 {
		allowed = names[0]
	}
	var frame upstreamFrame
	var content, reasoning strings.Builder
	var acc toolCallAccumulator
	err := walkUpstream(r, func(body map[string]any) error {
		if busy := busyFromSSEBody(body); busy != nil {
			busyErrorToFrame(&frame, busy)
		} else if errText, status, kind := upstreamError(body); errText != "" {
			frame.errText = errText
			frame.errStatus = status
			frame.errKind = kind
		}
		if usage, ok := body["usage"]; ok && usage != nil {
			raw, _ := json.Marshal(usage)
			frame.usage = raw
		}
		choices, _ := body["choices"].([]any)
		if len(choices) == 0 {
			return nil
		}
		choice, _ := choices[0].(map[string]any)
		if choice == nil {
			return nil
		}
		if finish, _ := choice["finish_reason"].(string); finish != "" {
			frame.finish = finish
		}
		delta, _ := choice["delta"].(map[string]any)
		message, _ := choice["message"].(map[string]any)
		part := delta
		if part == nil {
			part = message
		}
		if part == nil {
			return nil
		}
		if text, _ := part["content"].(string); text != "" {
			content.WriteString(text)
		}
		if text, _ := part["reasoning_content"].(string); text != "" {
			reasoning.WriteString(text)
		}
		if tools, _ := part["tool_calls"].([]any); len(tools) > 0 {
			acc.add(tools)
		}
		return nil
	})
	frame.content = content.String()
	frame.reasoning = reasoning.String()
	frame.tools = acc.encode()
	if len(frame.tools) == 0 && frame.content != "" {
		if clean, tools, ok := recoverToolTagsFromContent(frame.content, nil, allowed); ok {
			frame.content = clean
			frame.tools = tools
			if frame.finish == "" || frame.finish == "stop" {
				frame.finish = "tool_calls"
			}
		}
	}
	if len(frame.tools) > 0 {
		frame.tools = repairToolCallArgumentsJSON(frame.tools)
	}
	return frame, err
}

// toolCallAccumulator merges streamed tool_call deltas. A call is one slot:
// id, type and function name keep their first non-empty value, arguments
// concatenate. Identity is the id when the frame carries one, and the index
// only when it does not. The upstream reuses index 0 for a new call; a
// different id still opens a new slot, and a fragment that repeats an id
// appends to that call even when its index points somewhere else.
type toolCallAccumulator struct {
	order []int
	calls map[int]*accumulatedToolCall
	byID  map[string]int
	next  int
}

type accumulatedToolCall struct {
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Index    int    `json:"index"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (a *toolCallAccumulator) add(tools []any) {
	if a.calls == nil {
		a.calls = map[int]*accumulatedToolCall{}
		a.byID = map[string]int{}
	}
	for position, rawTool := range tools {
		tool, _ := rawTool.(map[string]any)
		if tool == nil {
			continue
		}
		id, _ := tool["id"].(string)
		index, hasIndex := toolIndex(tool, position)
		var call *accumulatedToolCall
		if id != "" {
			if slot, ok := a.byID[id]; ok {
				index = slot
				call = a.calls[slot]
			}
		} else if hasIndex {
			call = a.calls[index]
		}
		if call == nil {
			if _, taken := a.calls[index]; taken || !hasIndex {
				index = a.next
			}
			call = &accumulatedToolCall{Index: index}
			a.calls[index] = call
			a.order = append(a.order, index)
		}
		if index >= a.next {
			a.next = index + 1
		}
		if id != "" && call.ID == "" {
			call.ID = id
		}
		if call.ID != "" {
			a.byID[call.ID] = call.Index
		}
		if typ, _ := tool["type"].(string); typ != "" && call.Type == "" {
			call.Type = typ
		}
		if fn, _ := tool["function"].(map[string]any); fn != nil {
			if name, _ := fn["name"].(string); name != "" && call.Function.Name == "" {
				call.Function.Name = name
			}
			if args, _ := fn["arguments"].(string); args != "" {
				call.Function.Arguments += args
			}
		}
		tool["index"] = float64(call.Index)
	}
}

// toolIndex reads a non-negative integer index. A missing or malformed index
// falls back to the call's position inside the frame.
func toolIndex(tool map[string]any, position int) (int, bool) {
	n, ok := tool["index"].(float64)
	if !ok || n < 0 || n != float64(int(n)) {
		return position, false
	}
	return int(n), true
}

func (a *toolCallAccumulator) encode() json.RawMessage {
	if len(a.order) == 0 {
		return nil
	}
	sort.Ints(a.order)
	out := make([]*accumulatedToolCall, 0, len(a.order))
	for _, index := range a.order {
		out = append(out, a.calls[index])
	}
	raw, _ := json.Marshal(out)
	return repairToolCallArgumentsJSON(raw)
}

func upstreamError(body map[string]any) (string, int, string) {
	raw, ok := body["error"]
	if !ok || raw == nil {
		return "", 0, ""
	}
	encoded, _ := json.Marshal(raw)
	var errBody struct {
		Message string `json:"message"`
		Code    any    `json:"code"`
		Type    string `json:"type"`
	}
	_ = json.Unmarshal(encoded, &errBody)
	message := strings.TrimSpace(errBody.Message)
	if message == "" {
		message = strings.TrimSpace(string(encoded))
	}
	kind := accounts.KindUnavailable
	status := http.StatusBadGateway
	code := fmt.Sprint(errBody.Code)
	if code == "insufficient_quota" || strings.Contains(strings.ToLower(message), "quota") {
		kind = accounts.KindQuota
		status = http.StatusTooManyRequests
	}
	return message, status, kind
}

func walkUpstream(r io.Reader, fn func(map[string]any) error) error {
	scanner, release := stream.NewScanner(r, 4<<20)
	defer release()
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			// Explicit terminator: finish without waiting for transport EOF.
			return nil
		}
		if data == "" {
			continue
		}
		var outer map[string]any
		if json.Unmarshal([]byte(data), &outer) != nil {
			continue
		}
		body := outer
		if nested, ok := outer["body"]; ok {
			switch typed := nested.(type) {
			case string:
				var inner map[string]any
				if json.Unmarshal([]byte(typed), &inner) == nil {
					body = inner
				}
			case map[string]any:
				body = typed
			}
		}
		if err := fn(body); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// peekUpstreamErrorDetail inspects the already-peeked SSE head for an
// error-only envelope (used to catch image conversion timeouts before any
// client bytes are written so Direct can retry the same account once).
func peekUpstreamErrorDetail(resp *http.Response) string {
	if resp == nil || resp.Body == nil {
		return ""
	}
	br := bufio.NewReader(resp.Body)
	var pending bytes.Buffer
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			pending.WriteString(line)
			trimmed := strings.TrimSpace(line)
			if data, ok := strings.CutPrefix(trimmed, "data:"); ok {
				payload := strings.TrimSpace(data)
				if meaningfulDataLine(payload) {
					var outer map[string]any
					if json.Unmarshal([]byte(payload), &outer) == nil {
						body := outer
						if nested, ok := outer["body"]; ok {
							switch typed := nested.(type) {
							case string:
								var inner map[string]any
								if json.Unmarshal([]byte(typed), &inner) == nil {
									body = inner
								}
							case map[string]any:
								body = typed
							}
						}
						frame := frameFromBody(body, nil)
						resp.Body = peekedBody{Reader: io.MultiReader(&pending, br), Closer: resp.Body}
						if frame.errText != "" && frame.content == "" && frame.reasoning == "" && len(frame.tools) == 0 {
							return frame.errText
						}
						return ""
					}
					resp.Body = peekedBody{Reader: io.MultiReader(&pending, br), Closer: resp.Body}
					return ""
				}
			}
		}
		if err != nil {
			resp.Body = peekedBody{Reader: io.MultiReader(&pending, br), Closer: resp.Body}
			return ""
		}
	}
}

func rewriteUpstreamSSE(resp *http.Response, model string, names ...map[string]struct{}) *http.Response {
	pr, pw := io.Pipe()
	// Both the converter goroutine and the caller may close upstream; Once
	// keeps non-idempotent wrappers (cancelOnCloseBody) race-free.
	closeUpstream := sync.OnceValue(resp.Body.Close)
	go func() {
		defer func() { _ = closeUpstream() }()
		recovered := recoverToolTagStream(resp.Body, names...)
		defer recovered.Close()
		err := writeOpenAIChunks(pw, recovered, model)
		_ = pw.CloseWithError(err)
	}()
	headers := resp.Header.Clone()
	headers.Set("Content-Type", "text/event-stream")
	headers.Del("Content-Length")
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     headers,
		Body:       &convertedBody{pr: pr, closeUpstream: closeUpstream},
		Request:    resp.Request,
	}
}

// convertedBody closes the pipe reader so a blocked converter goroutine
// unblocks, and closes the upstream body so the connection is released even
// when the consumer stops reading early.
type convertedBody struct {
	pr            *io.PipeReader
	closeUpstream func() error
}

func (b *convertedBody) Read(p []byte) (int, error) { return b.pr.Read(p) }

func (b *convertedBody) Close() error {
	_ = b.pr.CloseWithError(io.ErrClosedPipe)
	return b.closeUpstream()
}

// newCompletionID returns one OpenAI completion id per request. Clients that
// merge assistant chunks by id must not see two requests share one (#292).
func newCompletionID() string {
	id, err := randomUUID()
	if err != nil {
		return fmt.Sprintf("chatcmpl-qoder-%d", time.Now().UnixNano())
	}
	return "chatcmpl-" + strings.ReplaceAll(id, "-", "")
}

func writeOpenAIChunks(w io.Writer, src io.Reader, model string) error {
	completionID := newCompletionID()
	var sawFinish, sawTools, sawPayload, sawError bool
	var lastUsage any
	var lastChunkEmittedHadUsage bool
	// One accumulator for the whole stream: a reused index on a later frame
	// must keep the slot assigned on the earlier frame.
	var toolSlots toolCallAccumulator
	err := walkUpstream(src, func(body map[string]any) error {
		if upstreamModel, _ := body["model"].(string); strings.TrimSpace(upstreamModel) != "" {
			model = strings.TrimSpace(upstreamModel)
		}
		frame := frameFromBody(body, &toolSlots)
		if frame.finish != "" {
			sawFinish = true
		}
		if frame.content != "" || frame.reasoning != "" || len(frame.tools) > 0 || frame.usage != nil {
			sawPayload = true
		}
		if len(frame.tools) > 0 {
			sawTools = true
		}
		if frame.errText != "" && frame.content == "" && frame.reasoning == "" && len(frame.tools) == 0 {
			sawError = true
			errPayload := map[string]any{"message": frame.errText, "type": "api_error", "code": frame.busyCode}
			if frame.busyCode != "" {
				// Preserve the model-level queue semantics across the relay so
				// the gateway classifies it as 429 upstream_queued instead of a
				// generic 502 (or the upstream_empty misreport).
				errPayload["status"] = frame.errStatus
				errPayload["kind"] = frame.errKind
				if frame.retryAfter > 0 {
					seconds := int((frame.retryAfter + time.Second - 1) / time.Second)
					if seconds < 1 {
						seconds = 1
					}
					errPayload["retry_after"] = seconds
				}
			}
			payload, _ := json.Marshal(map[string]any{"error": errPayload})
			_, err := fmt.Fprintf(w, "data: %s\n\n", payload)
			return err
		}
		chunk := map[string]any{
			"id": completionID, "object": "chat.completion.chunk", "model": model,
			"choices": []any{map[string]any{"index": 0, "delta": deltaOf(frame), "finish_reason": emptyOrNil(frame.finish)}},
		}
		if len(frame.usage) > 0 {
			var rawUsage any
			if json.Unmarshal(frame.usage, &rawUsage) == nil {
				if usage, ok := rawUsage.(map[string]any); ok {
					normalizePromptCacheUsage(usage)
					chunk["usage"] = usage
					lastUsage = usage
				} else {
					chunk["usage"] = rawUsage
					lastUsage = rawUsage
				}
			}
		} else if frame.finish != "" && lastUsage != nil {
			chunk["usage"] = lastUsage
		}
		lastChunkEmittedHadUsage = chunk["usage"] != nil
		payload, err := json.Marshal(chunk)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "data: %s\n\n", payload)
		return err
	})
	if err != nil {
		return err
	}
	// Secondary salvage only when Cosy never sent a finish_reason. If the
	// upstream already closed with tool_calls/finish/usage, leave it alone.
	if !sawFinish {
		if sawPayload {
			// Upstream streamed real content but was cut before a terminal
			// finish_reason. Derive tool_calls from present tool payloads;
			// otherwise omit finish_reason rather than inventing "stop".
			// Still emit a trailing usage chunk when usage never rode the
			// last frame.
			if sawTools || (lastUsage != nil && !lastChunkEmittedHadUsage) {
				choice := map[string]any{"index": 0, "delta": map[string]any{}}
				if sawTools {
					choice["finish_reason"] = "tool_calls"
				}
				chunk := map[string]any{
					"id": completionID, "object": "chat.completion.chunk", "model": model,
					"choices": []any{choice},
				}
				if lastUsage != nil {
					chunk["usage"] = lastUsage
				}
				payload, err := json.Marshal(chunk)
				if err != nil {
					return err
				}
				if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
					return err
				}
			}
		} else if !sawError {
			// Empty upstream stream that slipped past the pre-relay guard:
			// surface it as an error frame so the gateway classifies and logs
			// the failure instead of reporting a successful empty answer.
			err := emptyUpstreamError()
			payload, _ := json.Marshal(map[string]any{"error": map[string]any{"message": err.Error(), "type": "api_error"}})
			if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
				return err
			}
		}
	} else if !lastChunkEmittedHadUsage && lastUsage != nil {
		chunk := map[string]any{
			"id": completionID, "object": "chat.completion.chunk", "model": model,
			"choices": []any{},
			"usage":   lastUsage,
		}
		payload, err := json.Marshal(chunk)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
			return err
		}
	}
	_, err = io.WriteString(w, "data: [DONE]\n\n")
	return err
}

func normalizePromptCacheUsage(usage map[string]any) {
	if usage == nil {
		return
	}
	var cachedTokens any
	if ptd, ok := usage["prompt_tokens_details"].(map[string]any); ok {
		cachedTokens = ptd["cached_tokens"]
	}
	if cachedTokens == nil {
		cachedTokens = usage["cache_read_tokens"]
	}
	if cachedTokens == nil {
		cachedTokens = usage["prompt_cache_hit_tokens"]
	}
	if cachedTokens == nil {
		return
	}
	if _, ok := usage["cache_read_tokens"]; !ok {
		usage["cache_read_tokens"] = cachedTokens
	}
	if _, ok := usage["prompt_cache_hit_tokens"]; !ok {
		usage["prompt_cache_hit_tokens"] = cachedTokens
	}
	if _, ok := usage["prompt_tokens_details"]; !ok {
		usage["prompt_tokens_details"] = map[string]any{"cached_tokens": cachedTokens}
	}
}

func frameFromBody(body map[string]any, toolSlots *toolCallAccumulator) upstreamFrame {
	var frame upstreamFrame
	if busy := busyFromSSEBody(body); busy != nil {
		busyErrorToFrame(&frame, busy)
	} else if errText, status, kind := upstreamError(body); errText != "" {
		frame.errText = errText
		frame.errStatus = status
		frame.errKind = kind
	}
	if usage, ok := body["usage"]; ok && usage != nil {
		raw, _ := json.Marshal(usage)
		frame.usage = raw
	}
	choices, _ := body["choices"].([]any)
	if len(choices) == 0 {
		return frame
	}
	choice, _ := choices[0].(map[string]any)
	if choice == nil {
		return frame
	}
	if finish, _ := choice["finish_reason"].(string); finish != "" {
		frame.finish = finish
	}
	delta, _ := choice["delta"].(map[string]any)
	message, _ := choice["message"].(map[string]any)
	part := delta
	if part == nil {
		part = message
	}
	if part == nil {
		return frame
	}
	if text, _ := part["content"].(string); text != "" {
		frame.content = text
	}
	if text, _ := part["reasoning_content"].(string); text != "" {
		frame.reasoning = text
	}
	if tools, _ := part["tool_calls"].([]any); len(tools) > 0 {
		// Renumber before the chunk leaves, sharing slots with every
		// earlier frame of this stream. A client that merges by index
		// then keeps parallel calls apart when the upstream reused 0.
		if toolSlots != nil {
			toolSlots.add(tools)
		}
		raw, _ := json.Marshal(tools)
		frame.tools = raw
	}
	return frame
}

func deltaOf(frame upstreamFrame) map[string]any {
	delta := map[string]any{}
	if frame.content != "" {
		delta["content"] = frame.content
	}
	if frame.reasoning != "" {
		delta["reasoning_content"] = frame.reasoning
	}
	if len(frame.tools) > 0 {
		var tools any
		if json.Unmarshal(frame.tools, &tools) == nil {
			delta["tool_calls"] = tools
		}
	}
	return delta
}

func emptyOrNil(value string) any {
	if value == "" {
		return nil
	}
	return value
}
