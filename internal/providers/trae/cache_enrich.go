package trae

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"math/big"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Trae's Solo SSE token_usage can report explicit zero cache counts even when
// the session actually hit the prompt cache. The session billing endpoint
// records the real counts; fetch them after the stream ends and merge them
// only when validation succeeds. Fail closed: any error keeps the SSE usage.
const (
	sessionUsageSource = "trae_session_usage"

	cacheEnrichDisableEnv = "CLI2API_TRAE_CACHE_ENRICH"
	cacheEnrichDebugEnv   = "CLI2API_TRAE_CACHE_ENRICH_DEBUG"

	defaultCacheEnrichTotalTimeout   = 900 * time.Millisecond
	maxCacheEnrichTotalTimeout       = time.Second
	defaultCacheEnrichAttemptTimeout = 400 * time.Millisecond
	defaultCacheEnrichAttempts       = 3
	maxSessionIDBytes                = 256
	maxSessionUsageBodyBytes         = 64 << 10

	defaultCacheEnrichLogInterval = 5 * time.Minute
	maxCacheEnrichLogEntries      = 256
	maxCacheEnrichDebugLines      = 50
)

var defaultCacheEnrichRetryDelays = []time.Duration{
	100 * time.Millisecond,
	150 * time.Millisecond,
}

// Failure reasons are a fixed, low-cardinality vocabulary: they are logged and
// used as throttle keys, so never put response text, tokens, or session ids in
// them.
const (
	cacheEnrichReasonSuccess         = "success"
	cacheEnrichReasonDisabled        = "disabled"
	cacheEnrichReasonMissingSession  = "missing_session_id"
	cacheEnrichReasonInvalidSession  = "invalid_session_id"
	cacheEnrichReasonInvalidUsage    = "invalid_usage"
	cacheEnrichReasonTimeout         = "timeout"
	cacheEnrichReasonCanceled        = "canceled"
	cacheEnrichReasonTransportError  = "transport_error"
	cacheEnrichReasonHTTPStatus      = "http_status"
	cacheEnrichReasonResponseTooBig  = "response_too_large"
	cacheEnrichReasonInvalidJSON     = "invalid_json"
	cacheEnrichReasonShapeMissing    = "shape_missing"
	cacheEnrichReasonSessionMismatch = "session_mismatch"
	cacheEnrichReasonTokenMismatch   = "token_mismatch"
	cacheEnrichReasonInvalidValues   = "invalid_values"
)

var defaultCacheEnrichDiagnostics = newCacheEnrichDiagnostics()

type sessionCacheTokens struct {
	Read  int
	Write int
}

type sessionUsageEnricher struct {
	ctx          context.Context
	client       *http.Client
	credential   Credential
	accountID    string
	diag         *cacheEnrichDiagnostics
	totalTimeout time.Duration
	attemptTO    time.Duration
	retryDelays  []time.Duration
	attempts     int
}

type cacheEnrichLogRecord struct {
	reason        string
	detail        string
	status        int
	sessionID     string
	ssePrompt     int
	sseCompletion int
	billInput     int64
	billOutput    int64
	attempts      int
	elapsed       time.Duration
	read          int
	write         int
	tooLargeBytes int
}

type cacheEnrichLogEntry struct {
	lastLog    time.Time
	suppressed int
}

// cacheEnrichDiagnostics emits redacted, rate-limited enrichment diagnostics.
// The first failure per account/reason (and the first success) is always
// logged so the first live failure reason is visible after deploy; repeats
// within the interval are counted and reported on the next emitted line.
type cacheEnrichDiagnostics struct {
	mu         sync.Mutex
	interval   time.Duration
	entries    map[string]cacheEnrichLogEntry
	now        func() time.Time
	logf       func(format string, args ...any)
	debug      bool
	debugLines int
	debugCap   int
}

func newCacheEnrichDiagnostics() *cacheEnrichDiagnostics {
	return &cacheEnrichDiagnostics{
		interval: defaultCacheEnrichLogInterval,
		entries:  map[string]cacheEnrichLogEntry{},
		now:      time.Now,
		logf:     log.Printf,
		debug:    cacheEnrichDebugEnabled(),
		debugCap: maxCacheEnrichDebugLines,
	}
}

func cacheEnrichDebugEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(cacheEnrichDebugEnv))) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

// maskSessionID keeps enough prefix/suffix to correlate lines without logging
// the full upstream session identifier.
func maskSessionID(sessionID string) string {
	trimmed := strings.TrimSpace(sessionID)
	if trimmed == "" {
		return "-"
	}
	runes := []rune(trimmed)
	if len(runes) <= 8 {
		return "***"
	}
	return string(runes[:4]) + "..." + string(runes[len(runes)-4:])
}

func (d *cacheEnrichDiagnostics) shouldLog(key string, now time.Time) (bool, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.entries == nil {
		d.entries = map[string]cacheEnrichLogEntry{}
	}
	interval := d.interval
	if interval <= 0 {
		interval = defaultCacheEnrichLogInterval
	}
	if entry, ok := d.entries[key]; ok {
		if now.Sub(entry.lastLog) < interval {
			entry.suppressed++
			d.entries[key] = entry
			return false, 0
		}
		suppressed := entry.suppressed
		d.entries[key] = cacheEnrichLogEntry{lastLog: now}
		return true, suppressed
	}
	if len(d.entries) >= maxCacheEnrichLogEntries {
		d.entries = map[string]cacheEnrichLogEntry{}
	}
	d.entries[key] = cacheEnrichLogEntry{lastLog: now}
	return true, 0
}

func (d *cacheEnrichDiagnostics) logOutcome(accountID string, rec cacheEnrichLogRecord) {
	if d == nil || d.logf == nil {
		return
	}
	nowFn := d.now
	if nowFn == nil {
		nowFn = time.Now
	}
	key := accountID + "|" + rec.reason
	if rec.status != 0 {
		key += "|" + strconv.Itoa(rec.status)
	}
	if rec.detail != "" {
		key += "|" + rec.detail
	}
	shouldLog, suppressed := d.shouldLog(key, nowFn())
	if !shouldLog {
		return
	}
	session := maskSessionID(rec.sessionID)
	elapsedMS := rec.elapsed.Milliseconds()
	if elapsedMS < 0 {
		elapsedMS = 0
	}
	var b strings.Builder
	if rec.reason == cacheEnrichReasonSuccess {
		fmt.Fprintf(&b, "trae cache enrich: ok account=%s session=%s read=%d write=%d attempts=%d elapsed_ms=%d",
			accountID, session, rec.read, rec.write, rec.attempts, elapsedMS)
	} else {
		fmt.Fprintf(&b, "trae cache enrich: failed account=%s reason=%s session=%s attempts=%d elapsed_ms=%d",
			accountID, rec.reason, session, rec.attempts, elapsedMS)
		if rec.status != 0 {
			fmt.Fprintf(&b, " status=%d", rec.status)
		}
		if rec.detail != "" {
			fmt.Fprintf(&b, " detail=%s", rec.detail)
		}
		switch rec.reason {
		case cacheEnrichReasonTokenMismatch, cacheEnrichReasonInvalidValues:
			fmt.Fprintf(&b, " sse_prompt=%d sse_completion=%d bill_input=%d bill_output=%d",
				rec.ssePrompt, rec.sseCompletion, rec.billInput, rec.billOutput)
		case cacheEnrichReasonInvalidUsage:
			fmt.Fprintf(&b, " sse_prompt=%d sse_completion=%d", rec.ssePrompt, rec.sseCompletion)
		}
		if rec.tooLargeBytes > 0 {
			fmt.Fprintf(&b, " bytes=%d", rec.tooLargeBytes)
		}
	}
	if suppressed > 0 {
		fmt.Fprintf(&b, " suppressed=%d", suppressed)
	}
	d.logf("%s", b.String())
}

// debugSkip logs bounded, opt-in skip diagnostics (CLI2API_TRAE_CACHE_ENRICH_DEBUG=1)
// so operators can distinguish "no usage parsed" or "cache already present"
// from a lookup that was never attempted.
func (d *cacheEnrichDiagnostics) debugSkip(accountID, reason, sessionID string, ssePrompt, sseCompletion int) {
	if d == nil || !d.debug {
		return
	}
	d.mu.Lock()
	capLines := d.debugCap
	if capLines <= 0 {
		capLines = maxCacheEnrichDebugLines
	}
	if d.debugLines >= capLines {
		d.mu.Unlock()
		return
	}
	d.debugLines++
	d.mu.Unlock()
	if d.logf == nil {
		return
	}
	d.logf("trae cache enrich: debug account=%s skip=%s session=%s sse_prompt=%d sse_completion=%d",
		accountID, reason, maskSessionID(sessionID), ssePrompt, sseCompletion)
}

func cacheEnrichDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(cacheEnrichDisableEnv))) {
	case "0", "false", "off", "no", "disabled":
		return true
	}
	return false
}

func (c *Client) newSessionUsageEnricher(ctx context.Context, client *http.Client, credential Credential, accountID string) *sessionUsageEnricher {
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
		accountID:    accountID,
		diag:         defaultCacheEnrichDiagnostics,
		totalTimeout: c.cacheEnrichTotalTimeout,
		attemptTO:    c.cacheEnrichAttemptTimeout,
		retryDelays:  c.cacheEnrichRetryDelays,
	}
}

// enrich fetches the session billing record with a strict total deadline and
// short bounded retries (the billing row can lag the Solo done event). It
// returns ok=false on any timeout, transport/auth error, invalid JSON, shape
// mismatch, or token mismatch so callers keep the original SSE usage untouched.
func (e *sessionUsageEnricher) enrich(sessionID string, promptTokens, completionTokens int) (sessionCacheTokens, bool) {
	if e == nil || e.client == nil || e.ctx == nil {
		return sessionCacheTokens{}, false
	}
	started := time.Now()
	rawSessionID := sessionID
	sessionID = strings.TrimSpace(sessionID)
	if cacheEnrichDisabled() {
		e.diag.logOutcome(e.accountID, cacheEnrichLogRecord{
			reason: cacheEnrichReasonDisabled, sessionID: rawSessionID, elapsed: time.Since(started),
		})
		return sessionCacheTokens{}, false
	}
	if sessionID == "" {
		e.diag.logOutcome(e.accountID, cacheEnrichLogRecord{
			reason: cacheEnrichReasonMissingSession, elapsed: time.Since(started),
		})
		return sessionCacheTokens{}, false
	}
	if len(sessionID) > maxSessionIDBytes {
		e.diag.logOutcome(e.accountID, cacheEnrichLogRecord{
			reason: cacheEnrichReasonInvalidSession, sessionID: rawSessionID, elapsed: time.Since(started),
		})
		return sessionCacheTokens{}, false
	}
	if promptTokens <= 0 || completionTokens < 0 {
		detail := "prompt_tokens"
		if promptTokens > 0 {
			detail = "completion_tokens"
		}
		e.diag.logOutcome(e.accountID, cacheEnrichLogRecord{
			reason: cacheEnrichReasonInvalidUsage, detail: detail, sessionID: sessionID,
			ssePrompt: promptTokens, sseCompletion: completionTokens, elapsed: time.Since(started),
		})
		return sessionCacheTokens{}, false
	}
	if err := e.ctx.Err(); err != nil {
		reason := cacheEnrichReasonCanceled
		if errors.Is(err, context.DeadlineExceeded) {
			reason = cacheEnrichReasonTimeout
		}
		e.diag.logOutcome(e.accountID, cacheEnrichLogRecord{
			reason: reason, sessionID: sessionID, elapsed: time.Since(started),
		})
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
	attempted := 0
	var last cacheEnrichAttempt
	for i := 0; i < attempts; i++ {
		if i > 0 {
			delay := delays[len(delays)-1]
			if i-1 < len(delays) {
				delay = delays[i-1]
			}
			if !sleepContext(deadlineCtx, delay) {
				break
			}
		}
		if deadlineCtx.Err() != nil {
			break
		}
		attempted++
		last = e.fetchOnce(deadlineCtx, sessionID, promptTokens, completionTokens)
		if last.ok {
			e.diag.logOutcome(e.accountID, cacheEnrichLogRecord{
				reason: cacheEnrichReasonSuccess, sessionID: sessionID, attempts: attempted,
				elapsed: time.Since(started), read: last.tokens.Read, write: last.tokens.Write,
			})
			return last.tokens, true
		}
		if !last.retryable {
			break
		}
	}
	rec := cacheEnrichLogRecord{
		reason: last.reason, detail: last.detail, status: last.status, sessionID: sessionID,
		ssePrompt: promptTokens, sseCompletion: completionTokens,
		billInput: last.billInput, billOutput: last.billOutput,
		attempts: attempted, elapsed: time.Since(started), tooLargeBytes: last.tooLargeBytes,
	}
	if rec.reason == "" {
		switch {
		case e.ctx.Err() != nil:
			if errors.Is(e.ctx.Err(), context.DeadlineExceeded) {
				rec.reason = cacheEnrichReasonTimeout
			} else {
				rec.reason = cacheEnrichReasonCanceled
			}
		case deadlineCtx.Err() != nil:
			rec.reason = cacheEnrichReasonTimeout
		default:
			rec.reason = cacheEnrichReasonTransportError
		}
	}
	e.diag.logOutcome(e.accountID, rec)
	return sessionCacheTokens{}, false
}

type cacheEnrichAttempt struct {
	tokens        sessionCacheTokens
	ok            bool
	retryable     bool
	reason        string
	detail        string
	status        int
	billInput     int64
	billOutput    int64
	tooLargeBytes int
}

func (e *sessionUsageEnricher) fetchOnce(parent context.Context, sessionID string, promptTokens, completionTokens int) cacheEnrichAttempt {
	attemptTO := e.attemptTO
	if attemptTO <= 0 {
		attemptTO = defaultCacheEnrichAttemptTimeout
	}
	ctx, cancel := context.WithTimeout(parent, attemptTO)
	defer cancel()

	body, err := json.Marshal(map[string]string{"session_id": sessionID})
	if err != nil {
		return cacheEnrichAttempt{reason: cacheEnrichReasonTransportError, detail: "encode_request"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		e.credential.ChatBase()+pathSessionUsage, bytes.NewReader(body))
	if err != nil {
		return cacheEnrichAttempt{reason: cacheEnrichReasonTransportError, detail: "build_request"}
	}
	SetSessionUsageHeaders(req.Header, e.credential)
	resp, err := e.client.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return transportFailure(parent, ctx, err)
	}
	defer resp.Body.Close()
	payload, readErr := io.ReadAll(io.LimitReader(resp.Body, maxSessionUsageBodyBytes+1))
	if readErr != nil {
		return transportFailure(parent, ctx, readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		retryable := resp.StatusCode == http.StatusRequestTimeout ||
			resp.StatusCode == http.StatusTooManyRequests ||
			resp.StatusCode >= 500
		return cacheEnrichAttempt{
			reason: cacheEnrichReasonHTTPStatus, status: resp.StatusCode,
			retryable: retryable && parent.Err() == nil,
		}
	}
	if len(payload) > maxSessionUsageBodyBytes {
		return cacheEnrichAttempt{
			reason: cacheEnrichReasonResponseTooBig, tooLargeBytes: len(payload),
		}
	}
	parsed := parseSessionUsageDetailed(payload, sessionID, promptTokens, completionTokens)
	if !parsed.ok {
		// The row can be absent, malformed, or stale while billing catches up;
		// retry inside the same bounded deadline.
		return cacheEnrichAttempt{
			reason: parsed.reason, detail: parsed.detail,
			billInput: parsed.billInput, billOutput: parsed.billOutput,
			retryable: parent.Err() == nil,
		}
	}
	return cacheEnrichAttempt{tokens: parsed.tokens, ok: true}
}

func transportFailure(parent, attemptCtx context.Context, err error) cacheEnrichAttempt {
	if parentErr := parent.Err(); parentErr != nil {
		if errors.Is(parentErr, context.DeadlineExceeded) {
			return cacheEnrichAttempt{reason: cacheEnrichReasonTimeout}
		}
		if errors.Is(parentErr, context.Canceled) {
			return cacheEnrichAttempt{reason: cacheEnrichReasonCanceled}
		}
	}
	if errors.Is(attemptCtx.Err(), context.DeadlineExceeded) ||
		errors.Is(err, context.DeadlineExceeded) || isTimeoutError(err) {
		return cacheEnrichAttempt{reason: cacheEnrichReasonTimeout, retryable: parent.Err() == nil}
	}
	detail := "network"
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		detail = "eof"
	}
	return cacheEnrichAttempt{reason: cacheEnrichReasonTransportError, detail: detail, retryable: parent.Err() == nil}
}

func isTimeoutError(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

type sessionUsageParseResult struct {
	tokens     sessionCacheTokens
	ok         bool
	reason     string
	detail     string
	billInput  int64
	billOutput int64
}

func parseSessionUsageDetailed(payload []byte, sessionID string, promptTokens, completionTokens int) sessionUsageParseResult {
	decoded, ok := decodeJSONValue(payload)
	if !ok {
		return sessionUsageParseResult{reason: cacheEnrichReasonInvalidJSON}
	}
	root, ok := decoded.(map[string]any)
	if !ok {
		return sessionUsageParseResult{reason: cacheEnrichReasonShapeMissing, detail: "root"}
	}
	record, reason, detail := findSessionRecord(root, sessionID)
	if reason != "" {
		return sessionUsageParseResult{reason: reason, detail: detail}
	}
	responseSessionID, ok := lookupStringFold(record, "session_id", "sessionId")
	if !ok || strings.TrimSpace(responseSessionID) == "" {
		return sessionUsageParseResult{reason: cacheEnrichReasonShapeMissing, detail: "session_id"}
	}
	if strings.TrimSpace(responseSessionID) != sessionID {
		return sessionUsageParseResult{reason: cacheEnrichReasonSessionMismatch, detail: "different"}
	}

	var sources []map[string]any
	extraInvalid := false
	if rawExtra, hasExtra := lookupKeyFold(record, "extra_info", "extraInfo"); hasExtra {
		if extra, ok := decodeExtraInfo(rawExtra); ok {
			sources = append(sources, extra)
		} else {
			extraInvalid = true
		}
	}
	sources = append(sources, record)

	input := lookupToken(sources, "input_token", "input_tokens", "prompt_tokens", "inputToken")
	output := lookupToken(sources, "output_token", "output_tokens", "completion_tokens", "outputToken")
	cacheRead := lookupToken(sources, "cache_read_token", "cache_read_tokens", "cached_tokens", "cacheReadToken")
	cacheWrite := lookupToken(sources, "cache_write_token", "cache_write_tokens", "cache_creation_input_tokens", "cacheWriteToken")

	missing := func(field string) sessionUsageParseResult {
		detail := field
		if extraInvalid {
			detail = "extra_info"
		}
		return sessionUsageParseResult{reason: cacheEnrichReasonShapeMissing, detail: detail}
	}
	for _, check := range []struct {
		field  string
		lookup tokenLookup
	}{
		{"input_token", input},
		{"output_token", output},
		{"cache_read_token", cacheRead},
	} {
		if !check.lookup.present {
			return missing(check.field)
		}
		if !check.lookup.valid {
			return sessionUsageParseResult{reason: cacheEnrichReasonShapeMissing, detail: check.lookup.field}
		}
	}
	if cacheWrite.present && !cacheWrite.valid {
		return sessionUsageParseResult{reason: cacheEnrichReasonShapeMissing, detail: cacheWrite.field}
	}

	billInput, billOutput := input.value, output.value
	if billInput != int64(promptTokens) || billOutput != int64(completionTokens) {
		detail := "output"
		inputMismatch := billInput != int64(promptTokens)
		outputMismatch := billOutput != int64(completionTokens)
		switch {
		case inputMismatch && outputMismatch:
			detail = "both"
		case inputMismatch:
			detail = "input"
		}
		return sessionUsageParseResult{
			reason: cacheEnrichReasonTokenMismatch, detail: detail,
			billInput: billInput, billOutput: billOutput,
		}
	}
	if billInput <= 0 {
		return sessionUsageParseResult{
			reason: cacheEnrichReasonInvalidValues, detail: "input_token",
			billInput: billInput, billOutput: billOutput,
		}
	}
	if cacheRead.value < 0 || cacheRead.value > billInput {
		return sessionUsageParseResult{
			reason: cacheEnrichReasonInvalidValues, detail: "cache_read_token",
			billInput: billInput, billOutput: billOutput,
		}
	}
	var write int64
	if cacheWrite.present {
		write = cacheWrite.value
		if write < 0 || write > billInput {
			return sessionUsageParseResult{
				reason: cacheEnrichReasonInvalidValues, detail: "cache_write_token",
				billInput: billInput, billOutput: billOutput,
			}
		}
	}
	return sessionUsageParseResult{
		tokens: sessionCacheTokens{Read: int(cacheRead.value), Write: int(write)},
		ok:     true,
	}
}

func decodeJSONValue(payload []byte) (any, bool) {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, false
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	return value, true
}

func lookupKeyFold(m map[string]any, keys ...string) (any, bool) {
	if m == nil {
		return nil, false
	}
	for _, key := range keys {
		if value, ok := m[key]; ok {
			return value, true
		}
	}
	for _, key := range keys {
		for existing, value := range m {
			if strings.EqualFold(existing, key) {
				return value, true
			}
		}
	}
	return nil, false
}

func lookupStringFold(m map[string]any, keys ...string) (string, bool) {
	raw, ok := lookupKeyFold(m, keys...)
	if !ok || raw == nil {
		return "", false
	}
	value, ok := raw.(string)
	if !ok {
		return "", false
	}
	return value, true
}

func decodeExtraInfo(raw any) (map[string]any, bool) {
	return decodeExtraInfoDepth(raw, 0)
}

func decodeExtraInfoDepth(raw any, depth int) (map[string]any, bool) {
	if depth > 2 {
		return nil, false
	}
	switch value := raw.(type) {
	case map[string]any:
		return value, true
	case []any:
		if len(value) == 1 {
			if item, ok := value[0].(map[string]any); ok {
				return item, true
			}
		}
		return nil, false
	case string:
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return nil, false
		}
		decoded, ok := decodeJSONValue([]byte(trimmed))
		if !ok {
			return nil, false
		}
		return decodeExtraInfoDepth(decoded, depth+1)
	default:
		return nil, false
	}
}

func looksLikeSessionRecord(m map[string]any) bool {
	if m == nil {
		return false
	}
	if _, ok := lookupKeyFold(m, "extra_info", "extraInfo"); ok {
		return true
	}
	for _, key := range []string{
		"input_token", "input_tokens", "prompt_tokens", "inputToken",
		"output_token", "output_tokens", "completion_tokens", "outputToken",
		"cache_read_token", "cache_read_tokens", "cached_tokens", "cacheReadToken",
	} {
		if _, ok := lookupKeyFold(m, key); ok {
			return true
		}
	}
	return false
}

func findSessionRecord(root map[string]any, sessionID string) (map[string]any, string, string) {
	var walk func(obj map[string]any, depth int) (map[string]any, string, string, bool)
	walk = func(obj map[string]any, depth int) (map[string]any, string, string, bool) {
		if obj == nil || depth > 3 {
			return nil, "", "", false
		}
		if raw, ok := lookupKeyFold(obj, "user_usage_group_by_session", "userUsageGroupBySession"); ok {
			record, reason, detail := selectSessionRecord(raw, sessionID)
			if record != nil || reason != "" {
				return record, reason, detail, true
			}
		}
		if looksLikeSessionRecord(obj) {
			return obj, "", "", true
		}
		for _, key := range []string{"data", "result", "usage", "billing"} {
			raw, ok := lookupKeyFold(obj, key)
			if !ok {
				continue
			}
			child, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if record, reason, detail, found := walk(child, depth+1); found {
				return record, reason, detail, true
			}
		}
		return nil, "", "", false
	}
	if record, reason, detail, found := walk(root, 0); found {
		return record, reason, detail
	}
	return nil, cacheEnrichReasonShapeMissing, "user_usage_group_by_session"
}

func selectSessionRecord(raw any, sessionID string) (map[string]any, string, string) {
	switch value := raw.(type) {
	case map[string]any:
		return value, "", ""
	case []any:
		if len(value) == 0 {
			return nil, cacheEnrichReasonShapeMissing, "user_usage_group_by_session"
		}
		matched := make([]map[string]any, 0, 1)
		sawSessionID := false
		for _, item := range value {
			record, ok := item.(map[string]any)
			if !ok {
				continue
			}
			sid, ok := lookupStringFold(record, "session_id", "sessionId")
			if !ok || strings.TrimSpace(sid) == "" {
				continue
			}
			sawSessionID = true
			if strings.TrimSpace(sid) == sessionID {
				matched = append(matched, record)
			}
		}
		switch {
		case len(matched) == 1:
			return matched[0], "", ""
		case len(matched) > 1:
			return nil, cacheEnrichReasonShapeMissing, "ambiguous_session"
		case sawSessionID:
			return nil, cacheEnrichReasonSessionMismatch, "different"
		default:
			return nil, cacheEnrichReasonShapeMissing, "session_id"
		}
	default:
		return nil, cacheEnrichReasonShapeMissing, "user_usage_group_by_session"
	}
}

type tokenLookup struct {
	value   int64
	present bool
	valid   bool
	field   string
}

func lookupToken(sources []map[string]any, aliases ...string) tokenLookup {
	for _, source := range sources {
		if source == nil {
			continue
		}
		for _, alias := range aliases {
			raw, ok := lookupKeyFold(source, alias)
			if !ok || raw == nil {
				continue
			}
			value, ok := parseExactInt64(raw)
			if !ok {
				return tokenLookup{present: true, valid: false, field: alias}
			}
			return tokenLookup{value: value, present: true, valid: true, field: alias}
		}
	}
	field := ""
	if len(aliases) > 0 {
		field = aliases[0]
	}
	return tokenLookup{field: field}
}

func parseExactInt64(raw any) (int64, bool) {
	switch value := raw.(type) {
	case json.Number:
		return parseExactIntString(string(value))
	case string:
		return parseExactIntString(value)
	case int:
		return int64(value), true
	case int64:
		return value, true
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value ||
			value < math.MinInt64 || value > math.MaxInt64 {
			return 0, false
		}
		return int64(value), true
	default:
		return 0, false
	}
}

func parseExactIntString(raw string) (int64, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	if value, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		return value, true
	}
	rat, ok := new(big.Rat).SetString(trimmed)
	if !ok || rat.Denom().Cmp(big.NewInt(1)) != 0 || !rat.Num().IsInt64() {
		return 0, false
	}
	return rat.Num().Int64(), true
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
		if enricher != nil {
			enricher.diag.debugSkip(enricher.accountID, "no_usage", sessionID, 0, 0)
		}
		return usage
	}
	m, ok := usage.(map[string]any)
	if !ok {
		enricher.diag.debugSkip(enricher.accountID, "usage_not_object", sessionID, 0, 0)
		return usage
	}
	parsed := soloUsageFromMap(m)
	if parsed == nil {
		enricher.diag.debugSkip(enricher.accountID, "no_usage", sessionID, 0, 0)
		return usage
	}
	if !usageNeedsCacheEnrichment(parsed) {
		enricher.diag.debugSkip(enricher.accountID, "cache_present", sessionID, parsed.PromptTokens, parsed.CompletionTokens)
		return usage
	}
	tokens, ok := enricher.enrich(sessionID, parsed.PromptTokens, parsed.CompletionTokens)
	if !ok {
		return usage
	}
	applyCacheEnrichmentToMap(m, tokens)
	return m
}

func (c *Client) enrichAggregateUsage(ctx context.Context, client *http.Client, credential Credential, accountID string, aggregate *soloAggregate) {
	if c == nil || aggregate == nil {
		return
	}
	enricher := c.newSessionUsageEnricher(ctx, client, credential, accountID)
	if enricher == nil {
		return
	}
	if aggregate.Usage == nil {
		enricher.diag.debugSkip(accountID, "no_usage", aggregate.SessionID, 0, 0)
		return
	}
	if !usageNeedsCacheEnrichment(aggregate.Usage) {
		enricher.diag.debugSkip(accountID, "cache_present", aggregate.SessionID, aggregate.Usage.PromptTokens, aggregate.Usage.CompletionTokens)
		return
	}
	tokens, ok := enricher.enrich(aggregate.SessionID, aggregate.Usage.PromptTokens, aggregate.Usage.CompletionTokens)
	if !ok {
		return
	}
	applyCacheEnrichmentToUsage(aggregate.Usage, tokens)
	aggregate.UsageSource = sessionUsageSource
}
