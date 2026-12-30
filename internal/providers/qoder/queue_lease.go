package qoder

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	queueStatusPath = "/algo/api/v2/service/ask/queue/status"
	queueFinishPath = "/algo/api/v2/service/ask/finish?Encode=1"
)

// queueProtocolEnabled is the official queue lease. QD_QUEUE_PROTOCOL=0 keeps
// the previous 10605 backoff without polling or releasing a lease.
func queueProtocolEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("QD_QUEUE_PROTOCOL"))) {
	case "0", "off", "false", "no", "disable", "disabled":
		return false
	default:
		return true
	}
}

type queueState struct {
	isQueued         *bool
	serviceAvailable *bool
	queueType        string
	retryAfter       time.Duration
}

func (s queueState) ready() bool {
	if s.isQueued == nil || *s.isQueued {
		return false
	}
	if s.serviceAvailable != nil && !*s.serviceAvailable {
		return false
	}
	return true
}

// queueWait polls GET /algo/api/v2/service/ask/queue/status until the lease is
// ready or the deadline passes. A missing status endpoint returns false so the
// caller keeps the existing retry budget. Giving up is the caller's job.
func queueWait(ctx context.Context, client *http.Client, session *Session, region, requestSetID, modelKey, requestID, sessionID, queueType string, wait time.Duration) bool {
	if !queueProtocolEnabled() || strings.TrimSpace(requestSetID) == "" || session == nil {
		return false
	}
	if client == nil {
		client = http.DefaultClient
	}
	deadline := time.Now().Add(wait)
	if wait <= 0 {
		deadline = time.Now().Add(time.Second)
	}
	first := true
	retry := wait
	for {
		if !first {
			pause := retry
			if pause <= 0 {
				pause = 500 * time.Millisecond
			}
			if pause > 30*time.Second {
				pause = 30 * time.Second
			}
			if remain := time.Until(deadline); pause > remain {
				pause = remain
			}
			if pause > 0 {
				timer := time.NewTimer(pause)
				select {
				case <-ctx.Done():
					timer.Stop()
					return false
				case <-timer.C:
				}
			}
		}
		first = false
		if time.Now().After(deadline) && !first {
			return false
		}
		state, ok := queueStatus(ctx, client, session, region, requestSetID, modelKey, requestID, sessionID, queueType)
		if !ok {
			return false
		}
		if state.ready() {
			return true
		}
		if state.retryAfter > 0 {
			retry = state.retryAfter
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

func queueStatus(ctx context.Context, client *http.Client, session *Session, region, requestSetID, modelKey, requestID, sessionID, queueType string) (queueState, bool) {
	query := url.Values{}
	query.Set("requestSetId", requestSetID)
	query.Set("modelKey", modelKey)
	if strings.TrimSpace(queueType) != "" && queueType != "unknown" {
		query.Set("queueType", queueType)
	}
	rawURL := strings.TrimRight(gatewayBase(region), "/") + queueStatusPath + "?" + query.Encode()
	headers, err := session.Sign("", rawURL, time.Now())
	if err != nil {
		return queueState{}, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return queueState{}, false
	}
	for key, value := range headers {
		if strings.EqualFold(key, "Content-Type") || strings.EqualFold(key, "Accept") {
			continue
		}
		req.Header.Set(key, value)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Del("Content-Type")
	if requestID != "" {
		req.Header.Set("X-Request-ID", requestID)
	}
	if sessionID != "" {
		req.Header.Set("X-Session-ID", sessionID)
	}
	resp, err := client.Do(req)
	if err != nil {
		return queueState{}, false
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 {
		return queueState{}, false
	}
	state, ok := queueStateFromPayload(body)
	return state, ok
}

// queueFinish releases the lease with POST /algo/api/v2/service/ask/finish.
// Failure is ignored: the chat path must still surface the original queue error.
func queueFinish(ctx context.Context, client *http.Client, session *Session, region, modelKey, requestSetID, userID string, began time.Time) bool {
	if !queueProtocolEnabled() || strings.TrimSpace(requestSetID) == "" || session == nil {
		return false
	}
	if client == nil {
		client = http.DefaultClient
	}
	rawURL := strings.TrimRight(gatewayBase(region), "/") + queueFinishPath
	elapsed := time.Since(began).Milliseconds()
	if elapsed < 0 {
		elapsed = 0
	}
	inner, _ := json.Marshal(map[string]any{
		"model_key": modelKey, "request_set_id": requestSetID,
		"user_id": userID, "time_consumed": elapsed,
	})
	outer, _ := json.Marshal(map[string]any{"payload": string(inner), "encodeVersion": "1"})
	wire := EncodeBody(outer)
	headers, err := session.Sign(wire, rawURL, time.Now())
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, strings.NewReader(wire))
	if err != nil {
		return false
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
	return resp.StatusCode < 300
}

func gatewayBase(region string) string {
	endpoint := chatEndpoint(region)
	if parsed, err := url.Parse(endpoint); err == nil && parsed.Scheme != "" && parsed.Host != "" {
		return parsed.Scheme + "://" + parsed.Host
	}
	if strings.EqualFold(region, "cn") {
		return "https://gateway.qoder.com.cn"
	}
	return "https://api2.qoder.sh"
}

func queueStateFromPayload(raw []byte) (queueState, bool) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return queueState{}, false
	}
	pending := []any{value}
	for len(pending) > 0 && len(pending) < 32 {
		item := pending[0]
		pending = pending[1:]
		switch typed := item.(type) {
		case string:
			var nested any
			if json.Unmarshal([]byte(typed), &nested) == nil {
				pending = append(pending, nested)
			}
		case map[string]any:
			queued, qOK := queueBool(typed["isQueued"])
			available, aOK := queueBool(typed["serviceAvailable"])
			if qOK || aOK {
				state := queueState{queueType: queueString(typed["queueType"])}
				if qOK {
					state.isQueued = &queued
				}
				if aOK {
					state.serviceAvailable = &available
				}
				if seconds := intField(typed["retryAfterSeconds"]); seconds > 0 && seconds <= 86400 {
					state.retryAfter = time.Duration(seconds) * time.Second
				}
				return state, true
			}
			for _, key := range []string{"data", "result", "message", "body"} {
				if next, ok := typed[key]; ok {
					pending = append(pending, next)
				}
			}
		}
	}
	return queueState{}, false
}

func queueBool(value any) (bool, bool) {
	switch typed := value.(type) {
	case bool:
		return typed, true
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return false, false
}

func queueString(value any) string {
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

func intField(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case json.Number:
		n, _ := typed.Int64()
		return int(n)
	default:
		return 0
	}
}

func queueTypeFromBody(body []byte) string {
	state, ok := queueStateFromPayload(body)
	if !ok {
		return ""
	}
	if state.queueType == "" {
		return ""
	}
	if len(state.queueType) == 2 && state.queueType[0] == 'p' && state.queueType[1] >= '0' && state.queueType[1] <= '9' {
		return state.queueType
	}
	return ""
}

// queueLeaseIDs reads the ids the official finish/status calls require.
func queueLeaseIDs(plain map[string]any) (requestSetID, requestID, sessionID, userID, modelKey string) {
	requestSetID, _ = plain["request_set_id"].(string)
	requestID, _ = plain["request_id"].(string)
	sessionID, _ = plain["session_id"].(string)
	if model, ok := plain["model_config"].(map[string]any); ok {
		modelKey, _ = model["key"].(string)
	}
	return requestSetID, requestID, sessionID, "", modelKey
}
