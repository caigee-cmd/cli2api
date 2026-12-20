package trae

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Trae's Solo SSE token_usage can report explicit zero cache counts even when
// the session actually hit the prompt cache. The session billing endpoint
// records the real counts; fetch them after the stream ends and merge them
// only when validation succeeds. Fail closed: any error keeps the SSE usage.
const (
	sessionUsageSource = "trae_session_usage"

	cacheEnrichDisableEnv = "CLI2API_TRAE_CACHE_ENRICH"

	defaultCacheEnrichTotalTimeout   = 900 * time.Millisecond
	maxCacheEnrichTotalTimeout       = time.Second
	defaultCacheEnrichAttemptTimeout = 400 * time.Millisecond
	defaultCacheEnrichAttempts       = 3
	maxSessionIDBytes                = 256
	maxSessionUsageBodyBytes         = 64 << 10
)

var defaultCacheEnrichRetryDelays = []time.Duration{
	100 * time.Millisecond,
	150 * time.Millisecond,
}

type sessionCacheTokens struct {
	Read  int
	Write int
}

type sessionUsageEnricher struct {
	ctx          context.Context
	client       *http.Client
	credential   Credential
	totalTimeout time.Duration
	attemptTO    time.Duration
	retryDelays  []time.Duration
	attempts     int
}

func cacheEnrichDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(cacheEnrichDisableEnv))) {
	case "0", "false", "off", "no", "disabled":
		return true
	}
	return false
}

func (c *Client) newSessionUsageEnricher(ctx context.Context, client *http.Client, credential Credential) *sessionUsageEnricher {
	if c == nil || client == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return &sessionUsageEnricher{
		ctx:          ctx,
		client:       client,
		credential:   credential,
		totalTimeout: c.cacheEnrichTotalTimeout,
		attemptTO:    c.cacheEnrichAttemptTimeout,
		retryDelays:  c.cacheEnrichRetryDelays,
	}
}

// enrich fetches the session billing record with a strict total deadline and
// short bounded retries (the billing row can lag the Solo done event). It
// returns ok=false on any timeout, transport/auth error, invalid JSON, or
// token mismatch so callers keep the original SSE usage untouched.
func (e *sessionUsageEnricher) enrich(sessionID string, promptTokens, completionTokens int) (sessionCacheTokens, bool) {
	if e == nil || e.client == nil || e.ctx == nil || cacheEnrichDisabled() {
		return sessionCacheTokens{}, false
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || len(sessionID) > maxSessionIDBytes || promptTokens <= 0 || completionTokens < 0 {
		return sessionCacheTokens{}, false
	}
	if e.ctx.Err() != nil {
		return sessionCacheTokens{}, false
	}
	total := e.totalTimeout
	if total <= 0 {
		total = defaultCacheEnrichTotalTimeout
	}
	if total > maxCacheEnrichTotalTimeout {
		total = maxCacheEnrichTotalTimeout
	}
	deadlineCtx, cancel := context.WithTimeout(e.ctx, total)
	defer cancel()

	attempts := e.attempts
	if attempts <= 0 {
		attempts = defaultCacheEnrichAttempts
	}
	delays := e.retryDelays
	if len(delays) == 0 {
		delays = defaultCacheEnrichRetryDelays
	}
	for i := 0; i < attempts; i++ {
		if i > 0 {
			delay := delays[len(delays)-1]
			if i-1 < len(delays) {
				delay = delays[i-1]
			}
			if !sleepContext(deadlineCtx, delay) {
				return sessionCacheTokens{}, false
			}
		}
		if deadlineCtx.Err() != nil {
			return sessionCacheTokens{}, false
		}
		tokens, retryable, ok := e.fetchOnce(deadlineCtx, sessionID, promptTokens, completionTokens)
		if ok {
			return tokens, true
		}
		if !retryable {
			return sessionCacheTokens{}, false
		}
	}
	return sessionCacheTokens{}, false
}

func (e *sessionUsageEnricher) fetchOnce(parent context.Context, sessionID string, promptTokens, completionTokens int) (sessionCacheTokens, bool, bool) {
	attemptTO := e.attemptTO
	if attemptTO <= 0 {
		attemptTO = defaultCacheEnrichAttemptTimeout
	}
	ctx, cancel := context.WithTimeout(parent, attemptTO)
	defer cancel()

	body, err := json.Marshal(map[string]string{"session_id": sessionID})
	if err != nil {
		return sessionCacheTokens{}, false, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		e.credential.ChatBase()+pathSessionUsage, bytes.NewReader(body))
	if err != nil {
		return sessionCacheTokens{}, false, false
	}
	SetSessionUsageHeaders(req.Header, e.credential)
	resp, err := e.client.Do(req)
	if err != nil {
		return sessionCacheTokens{}, parent.Err() == nil, false
	}
	defer resp.Body.Close()
	payload, readErr := io.ReadAll(io.LimitReader(resp.Body, maxSessionUsageBodyBytes+1))
	if readErr != nil {
		return sessionCacheTokens{}, parent.Err() == nil, false
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		retryable := resp.StatusCode == http.StatusRequestTimeout ||
			resp.StatusCode == http.StatusTooManyRequests ||
			resp.StatusCode >= 500
		return sessionCacheTokens{}, retryable && parent.Err() == nil, false
	}
	if len(payload) > maxSessionUsageBodyBytes {
		return sessionCacheTokens{}, false, false
	}
	tokens, ok := parseSessionUsageResponse(payload, sessionID, promptTokens, completionTokens)
	if !ok {
		// The row can be absent or stale while billing catches up; retry
		// inside the same bounded deadline.
		return sessionCacheTokens{}, parent.Err() == nil, false
	}
	return tokens, false, true
}

func parseSessionUsageResponse(payload []byte, sessionID string, promptTokens, completionTokens int) (sessionCacheTokens, bool) {
	var envelope struct {
		Session *struct {
			SessionID string `json:"session_id"`
			ExtraInfo *struct {
				InputToken      *int64 `json:"input_token"`
				OutputToken     *int64 `json:"output_token"`
				CacheReadToken  *int64 `json:"cache_read_token"`
				CacheWriteToken *int64 `json:"cache_write_token"`
			} `json:"extra_info"`
		} `json:"user_usage_group_by_session"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil || envelope.Session == nil || envelope.Session.ExtraInfo == nil {
		return sessionCacheTokens{}, false
	}
	if strings.TrimSpace(envelope.Session.SessionID) != sessionID {
		return sessionCacheTokens{}, false
	}
	extra := envelope.Session.ExtraInfo
	if extra.InputToken == nil || extra.OutputToken == nil || extra.CacheReadToken == nil {
		return sessionCacheTokens{}, false
	}
	input, output, read := *extra.InputToken, *extra.OutputToken, *extra.CacheReadToken
	if input <= 0 || input != int64(promptTokens) || output != int64(completionTokens) {
		return sessionCacheTokens{}, false
	}
	if read < 0 || read > input {
		return sessionCacheTokens{}, false
	}
	var write int64
	if extra.CacheWriteToken != nil {
		write = *extra.CacheWriteToken
		if write < 0 || write > input {
			return sessionCacheTokens{}, false
		}
	}
	return sessionCacheTokens{Read: int(read), Write: int(write)}, true
}

func sleepContext(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func newRequestUUID() string {
	raw := randomHex(16)
	if len(raw) != 32 {
		return raw
	}
	return raw[0:8] + "-" + raw[8:12] + "-" + raw[12:16] + "-" + raw[16:20] + "-" + raw[20:32]
}

// usageNeedsCacheEnrichment reports whether SSE reported no positive cache
// token count. Missing fields and explicit zeros both qualify; any positive
// cache read or write means upstream already reported real cache data.
func usageNeedsCacheEnrichment(usage *soloUsage) bool {
	if usage == nil {
		return false
	}
	for _, value := range []*int{
		usage.CacheReadTokens,
		usage.CachedTokensDetails,
		usage.PromptCacheHitTokens,
		usage.CacheWriteTokens,
	} {
		if value != nil && *value > 0 {
			return false
		}
	}
	return true
}

func soloUsageFromMap(m map[string]any) *soloUsage {
	if m == nil {
		return nil
	}
	u := &soloUsage{
		PromptTokens:     intFromAny(m["prompt_tokens"]),
		CompletionTokens: intFromAny(m["completion_tokens"]),
	}
	if v, ok := m["cache_read_tokens"]; ok && v != nil {
		n := intFromAny(v)
		u.CacheReadTokens = &n
	}
	if v, ok := m["prompt_cache_hit_tokens"]; ok && v != nil {
		n := intFromAny(v)
		u.PromptCacheHitTokens = &n
	}
	if v, ok := m["cache_write_tokens"]; ok && v != nil {
		n := intFromAny(v)
		u.CacheWriteTokens = &n
	}
	if details, ok := m["prompt_tokens_details"].(map[string]any); ok {
		if v, ok := details["cached_tokens"]; ok && v != nil {
			n := intFromAny(v)
			u.CachedTokensDetails = &n
		}
	}
	return u
}

// applyCacheEnrichmentToMap writes the validated billing cache counts into the
// normalized OpenAI-shaped usage map, updating every alias already present so
// no contradictory zero field remains, and marks the usage source.
func applyCacheEnrichmentToMap(m map[string]any, tokens sessionCacheTokens) {
	if m == nil {
		return
	}
	m["cache_read_tokens"] = tokens.Read
	if _, ok := m["cache_read_input_tokens"]; ok {
		m["cache_read_input_tokens"] = tokens.Read
	}
	if _, ok := m["prompt_cache_hit_tokens"]; ok {
		m["prompt_cache_hit_tokens"] = tokens.Read
	}
	if _, ok := m["cached_tokens"]; ok {
		m["cached_tokens"] = tokens.Read
	}
	if _, ok := m["cached_content_token_count"]; ok {
		m["cached_content_token_count"] = tokens.Read
	}
	details, _ := m["prompt_tokens_details"].(map[string]any)
	if details == nil {
		details = map[string]any{}
		m["prompt_tokens_details"] = details
	}
	details["cached_tokens"] = tokens.Read
	if inputDetails, ok := m["input_tokens_details"].(map[string]any); ok {
		if _, has := inputDetails["cached_tokens"]; has {
			inputDetails["cached_tokens"] = tokens.Read
		}
		if _, has := inputDetails["cache_write_tokens"]; has {
			inputDetails["cache_write_tokens"] = tokens.Write
		}
	}
	m["cache_write_tokens"] = tokens.Write
	if _, ok := m["cache_creation_input_tokens"]; ok {
		m["cache_creation_input_tokens"] = tokens.Write
	}
	if _, ok := m["cache_creation_tokens"]; ok {
		m["cache_creation_tokens"] = tokens.Write
	}
	m["source"] = sessionUsageSource
}

func applyCacheEnrichmentToUsage(usage *soloUsage, tokens sessionCacheTokens) {
	if usage == nil {
		return
	}
	read := tokens.Read
	write := tokens.Write
	usage.CacheReadTokens = &read
	usage.PromptCacheHitTokens = &read
	usage.CachedTokensDetails = &read
	usage.CacheWriteTokens = &write
}

func enrichStreamUsage(enricher *sessionUsageEnricher, sessionID string, usage any) any {
	if enricher == nil || usage == nil {
		return usage
	}
	m, ok := usage.(map[string]any)
	if !ok {
		return usage
	}
	parsed := soloUsageFromMap(m)
	if !usageNeedsCacheEnrichment(parsed) {
		return usage
	}
	tokens, ok := enricher.enrich(sessionID, parsed.PromptTokens, parsed.CompletionTokens)
	if !ok {
		return usage
	}
	applyCacheEnrichmentToMap(m, tokens)
	return m
}

func (c *Client) enrichAggregateUsage(ctx context.Context, client *http.Client, credential Credential, aggregate *soloAggregate) {
	if c == nil || aggregate == nil || aggregate.Usage == nil || !usageNeedsCacheEnrichment(aggregate.Usage) {
		return
	}
	enricher := c.newSessionUsageEnricher(ctx, client, credential)
	tokens, ok := enricher.enrich(aggregate.SessionID, aggregate.Usage.PromptTokens, aggregate.Usage.CompletionTokens)
	if !ok {
		return
	}
	applyCacheEnrichmentToUsage(aggregate.Usage, tokens)
	aggregate.UsageSource = sessionUsageSource
}
