package trae

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func cacheTestPayload(t *testing.T) []byte {
	t.Helper()
	payload, err := Credential{
		AccessToken: "at", RefreshToken: "rt", UID: "u1", Domain: DomainCN,
		ExpiresAt: 4102444800, MachineID: "m1", DeviceID: "d1",
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func cacheTestSSE(sessionID, model string, usage map[string]any) string {
	meta := map[string]any{"model": model}
	if sessionID != "" {
		meta["session_id"] = sessionID
	}
	metaJSON, _ := json.Marshal(meta)
	var b strings.Builder
	fmt.Fprintf(&b, "event: metadata\ndata: %s\n\n", metaJSON)
	b.WriteString("event: output\ndata: {\"response\":\"hel\"}\n\n")
	b.WriteString("event: output\ndata: {\"response\":\"lo\"}\n\n")
	if usage != nil {
		usageJSON, _ := json.Marshal(usage)
		fmt.Fprintf(&b, "event: token_usage\ndata: %s\n\n", usageJSON)
	}
	b.WriteString("event: done\ndata: {\"finish_reason\":\"stop\"}\n\n")
	return b.String()
}

func cacheTestZeroUsage(prompt, completion int) map[string]any {
	return map[string]any{
		"prompt_tokens":               prompt,
		"completion_tokens":           completion,
		"cache_read_input_tokens":     0,
		"cache_creation_input_tokens": 0,
	}
}

func cacheTestBillingJSON(sessionID string, input, output, read, write int) string {
	return cacheTestBillingJSONCredits(sessionID, input, output, read, write, nil)
}

func cacheTestBillingJSONCredits(sessionID string, input, output, read, write int, credits *float64) string {
	record := map[string]any{
		"session_id": sessionID,
		"extra_info": map[string]any{
			"input_token":       input,
			"output_token":      output,
			"cache_read_token":  read,
			"cache_write_token": write,
		},
	}
	if credits != nil {
		record["credits_float"] = *credits
	}
	payload, _ := json.Marshal(map[string]any{
		"user_usage_group_by_session": record,
	})
	return string(payload)
}

func parseCacheTestChunks(t *testing.T, body string) ([]map[string]any, []map[string]any) {
	t.Helper()
	var chunks []map[string]any
	var usages []map[string]any
	for _, frame := range strings.Split(body, "\n\n") {
		for _, line := range strings.Split(frame, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if payload == "" || payload == "[DONE]" {
				continue
			}
			var chunk map[string]any
			if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
				t.Fatalf("invalid stream chunk %q: %v", payload, err)
			}
			chunks = append(chunks, chunk)
			if usage, ok := chunk["usage"].(map[string]any); ok && usage != nil {
				usages = append(usages, usage)
			}
		}
	}
	return chunks, usages
}

type capturedBillingRequest struct {
	method, path, accept, auth, cloudToken, ideToken, uid, appID, ideVersion, machineID, deviceID, requestID string
	body                                                                                                     map[string]any
}

type billingRecorder struct {
	mu   sync.Mutex
	reqs []capturedBillingRequest
}

func (r *billingRecorder) add(req capturedBillingRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, req)
}

func (r *billingRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reqs)
}

func (r *billingRecorder) snapshot() []capturedBillingRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]capturedBillingRequest, len(r.reqs))
	copy(out, r.reqs)
	return out
}

func captureBillingRequest(r *http.Request) capturedBillingRequest {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	return capturedBillingRequest{
		method: r.Method, path: r.URL.Path, accept: r.Header.Get("Accept"),
		auth: r.Header.Get("Authorization"), cloudToken: r.Header.Get("X-Cloudide-Token"),
		ideToken: r.Header.Get("X-Ide-Token"), uid: r.Header.Get("X-Uid"),
		appID: r.Header.Get("X-App-Id"), ideVersion: r.Header.Get("X-Ide-Version"),
		machineID: r.Header.Get("X-Machine-Id"), deviceID: r.Header.Get("X-Device-Id"),
		requestID: r.Header.Get("X-Request-Id"), body: body,
	}
}

func TestTraeSessionCacheEnrichmentStream(t *testing.T) {
	payload := cacheTestPayload(t)
	allowDone := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(allowDone) }) }
	defer release()
	billing := &billingRecorder{}
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathModels:
			_ = json.NewEncoder(w).Encode(map[string]any{"config_info_list": []map[string]any{{
				"config_name": "deepseek-v4.1-flash", "display_config": map[string]any{"display_name": "DS"},
			}}})
		case pathChat:
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			_, _ = io.WriteString(w, "event: metadata\ndata: {\"model\":\"deepseek-v4.1-flash\",\"session_id\":\"sess-1\"}\n\n")
			_, _ = io.WriteString(w, "event: output\ndata: {\"response\":\"hel\"}\n\n")
			flusher.Flush()
			<-allowDone
			_, _ = io.WriteString(w, "event: output\ndata: {\"response\":\"lo\"}\n\n")
			_, _ = io.WriteString(w, "event: token_usage\ndata: {\"prompt_tokens\":4035,\"completion_tokens\":11,\"cache_read_input_tokens\":0,\"cache_creation_input_tokens\":0}\n\n")
			_, _ = io.WriteString(w, "event: done\ndata: {\"finish_reason\":\"stop\"}\n\n")
			flusher.Flush()
		case pathSessionUsage:
			billing.add(captureBillingRequest(r))
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, cacheTestBillingJSON("sess-1", 4035, 11, 3968, 0))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	store.items = map[string][]byte{"acc1": payload}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, _, err := client.ChatStream(ctx, "acc1", translate.ChatRequest{Model: "deepseek-v4.1-flash"})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	// Content must reach the client before the upstream done event and the
	// billing enrichment run; this also proves deltas are not buffered.
	reader := bufio.NewReader(resp.Body)
	var preDone bytes.Buffer
	sawContent := false
	for {
		line, err := reader.ReadString('\n')
		preDone.WriteString(line)
		if strings.Contains(line, `"content":"hel"`) {
			sawContent = true
			break
		}
		if err != nil {
			t.Fatalf("content chunk did not arrive before done: %v body=%s", err, preDone.String())
		}
	}
	if !sawContent {
		t.Fatalf("missing content chunk: %s", preDone.String())
	}
	if billing.count() != 0 {
		t.Fatalf("billing must not run before upstream done, calls=%d", billing.count())
	}
	release()
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	body := preDone.String() + string(rest)
	chunks, usages := parseCacheTestChunks(t, body)
	if len(chunks) < 3 {
		t.Fatalf("expected content and terminal chunks, got %d: %s", len(chunks), body)
	}
	if len(usages) != 1 {
		t.Fatalf("expected exactly one usage frame, got %d: %s", len(usages), body)
	}
	usage := usages[0]
	wantInt := func(key string, want float64) {
		t.Helper()
		if got, ok := usage[key].(float64); !ok || got != want {
			t.Fatalf("usage[%q] = %v, want %v (usage=%v)", key, usage[key], want, usage)
		}
	}
	wantInt("prompt_tokens", 4035)
	wantInt("completion_tokens", 11)
	wantInt("cache_read_tokens", 3968)
	wantInt("cache_read_input_tokens", 3968)
	wantInt("cache_write_tokens", 0)
	wantInt("cache_creation_input_tokens", 0)
	wantInt("prompt_cache_hit_tokens", 3968)
	details, _ := usage["prompt_tokens_details"].(map[string]any)
	if details == nil || details["cached_tokens"] != float64(3968) {
		t.Fatalf("prompt_tokens_details = %v", usage["prompt_tokens_details"])
	}
	if usage["source"] != sessionUsageSource {
		t.Fatalf("usage source = %v, want %s", usage["source"], sessionUsageSource)
	}
	last := chunks[len(chunks)-1]
	choices, _ := last["choices"].([]any)
	if len(choices) == 0 || choices[0].(map[string]any)["finish_reason"] != "stop" {
		t.Fatalf("terminal chunk missing finish_reason: %v", last)
	}

	reqs := billing.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("billing calls = %d, want 1", len(reqs))
	}
	got := reqs[0]
	if got.method != http.MethodPost || got.path != pathSessionUsage || got.accept != "application/json" {
		t.Fatalf("billing request shape = %+v", got)
	}
	if got.auth != "Cloud-IDE-JWT at" || got.cloudToken != "at" || got.ideToken != "at" ||
		got.uid != "u1" || got.appID != AppID || got.ideVersion != IdeVersion ||
		got.machineID != "m1" || got.deviceID != "d1" || got.requestID == "" {
		t.Fatalf("billing headers incomplete = %+v", got)
	}
	if got.body["session_id"] != "sess-1" {
		t.Fatalf("billing body = %v", got.body)
	}
}

func TestTraeSessionCacheEnrichmentNonStream(t *testing.T) {
	payload := cacheTestPayload(t)
	billing := &billingRecorder{}
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathModels:
			_ = json.NewEncoder(w).Encode(map[string]any{"config_info_list": []map[string]any{{
				"config_name": "deepseek-v4.1-flash", "display_config": map[string]any{"display_name": "DS"},
			}}})
		case pathChat:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, cacheTestSSE("sess-nonstream", "deepseek-v4.1-flash", cacheTestZeroUsage(4035, 11)))
		case pathSessionUsage:
			billing.add(captureBillingRequest(r))
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, cacheTestBillingJSON("sess-nonstream", 4035, 11, 3968, 12))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	store.items = map[string][]byte{"acc1": payload}

	out, err := client.ChatNonStream(context.Background(), "acc1", translate.ChatRequest{Model: "deepseek-v4.1-flash"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Content != "hello" || out.PromptTokens != 4035 || out.CompletionTokens != 11 {
		t.Fatalf("outcome = %+v", out)
	}
	if out.CacheReadTokens == nil || *out.CacheReadTokens != 3968 {
		t.Fatalf("cache read = %v, want 3968", out.CacheReadTokens)
	}
	if out.CacheWriteTokens == nil || *out.CacheWriteTokens != 12 {
		t.Fatalf("cache write = %v, want 12", out.CacheWriteTokens)
	}
	if out.UsageSource != sessionUsageSource {
		t.Fatalf("usage source = %q, want %q", out.UsageSource, sessionUsageSource)
	}
	if billing.count() != 1 {
		t.Fatalf("billing calls = %d, want 1", billing.count())
	}
}

func TestTraeSessionCacheEnrichmentChatStreamRaw(t *testing.T) {
	payload := cacheTestPayload(t)
	billing := &billingRecorder{}
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathModels:
			_ = json.NewEncoder(w).Encode(map[string]any{"config_info_list": []map[string]any{{
				"config_name": "deepseek-v4.1-flash", "display_config": map[string]any{"display_name": "DS"},
			}}})
		case pathChat:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, cacheTestSSE("sess-raw", "deepseek-v4.1-flash", cacheTestZeroUsage(4035, 11)))
		case pathSessionUsage:
			billing.add(captureBillingRequest(r))
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, cacheTestBillingJSON("sess-raw", 4035, 11, 3000, 0))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	store.items = map[string][]byte{"acc1": payload}

	raw := json.RawMessage(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"custom_flag":true}`)
	resp, _, err := client.ChatStreamRaw(context.Background(), "acc1", raw, translate.ChatRequest{Model: "deepseek-v4.1-flash"}, providers.RequestOptions{Model: "deepseek-v4.1-flash"})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	_, usages := parseCacheTestChunks(t, string(body))
	if len(usages) != 1 || usages[0]["cache_read_tokens"] != float64(3000) || usages[0]["source"] != sessionUsageSource {
		t.Fatalf("raw stream usage = %v body=%s", usages, body)
	}
}

func TestTraeSessionCacheEnrichmentRetriesLaggingBilling(t *testing.T) {
	payload := cacheTestPayload(t)
	var calls int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathModels:
			_ = json.NewEncoder(w).Encode(map[string]any{"config_info_list": []map[string]any{{
				"config_name": "deepseek-v4.1-flash", "display_config": map[string]any{"display_name": "DS"},
			}}})
		case pathChat:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, cacheTestSSE("sess-lag", "deepseek-v4.1-flash", cacheTestZeroUsage(4035, 11)))
		case pathSessionUsage:
			n := atomic.AddInt32(&calls, 1)
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				// Billing row not settled yet: session exists but extra_info is absent.
				_, _ = io.WriteString(w, `{"user_usage_group_by_session":{"session_id":"sess-lag"}}`)
				return
			}
			_, _ = io.WriteString(w, cacheTestBillingJSON("sess-lag", 4035, 11, 3900, 20))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	store.items = map[string][]byte{"acc1": payload}
	client.cacheEnrichTotalTimeout = 300 * time.Millisecond
	client.cacheEnrichAttemptTimeout = 100 * time.Millisecond
	client.cacheEnrichRetryDelays = []time.Duration{time.Millisecond}

	out, err := client.ChatNonStream(context.Background(), "acc1", translate.ChatRequest{Model: "deepseek-v4.1-flash"})
	if err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("billing calls = %d, want 2", got)
	}
	if out.CacheReadTokens == nil || *out.CacheReadTokens != 3900 || out.CacheWriteTokens == nil || *out.CacheWriteTokens != 20 {
		t.Fatalf("cache = %v/%v", out.CacheReadTokens, out.CacheWriteTokens)
	}
	if out.UsageSource != sessionUsageSource {
		t.Fatalf("usage source = %q", out.UsageSource)
	}
}

func TestTraeSessionCacheEnrichmentFallsBackOnInvalidBilling(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		wantCalls int
	}{
		{name: "http 500", status: http.StatusInternalServerError, body: `{"error":"boom"}`},
		{name: "invalid json", status: http.StatusOK, body: `{not-json`},
		{name: "wrong session", status: http.StatusOK, body: cacheTestBillingJSON("other-session", 4035, 11, 3968, 0)},
		{name: "input mismatch", status: http.StatusOK, body: cacheTestBillingJSON("sess-fail", 4000, 11, 3968, 0)},
		{name: "output mismatch", status: http.StatusOK, body: cacheTestBillingJSON("sess-fail", 4035, 12, 3968, 0)},
		{name: "negative cache read", status: http.StatusOK, body: cacheTestBillingJSON("sess-fail", 4035, 11, -1, 0)},
		{name: "cache read over input", status: http.StatusOK, body: cacheTestBillingJSON("sess-fail", 4035, 11, 4036, 0)},
		{name: "negative cache write", status: http.StatusOK, body: cacheTestBillingJSON("sess-fail", 4035, 11, 10, -1)},
		{name: "missing cache read", status: http.StatusOK, body: `{"user_usage_group_by_session":{"session_id":"sess-fail","extra_info":{"input_token":4035,"output_token":11}}}`},
		{name: "auth failure", status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`, wantCalls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := cacheTestPayload(t)
			var calls int32
			client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case pathModels:
					_ = json.NewEncoder(w).Encode(map[string]any{"config_info_list": []map[string]any{{
						"config_name": "deepseek-v4.1-flash", "display_config": map[string]any{"display_name": "DS"},
					}}})
				case pathChat:
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, cacheTestSSE("sess-fail", "deepseek-v4.1-flash", cacheTestZeroUsage(4035, 11)))
				case pathSessionUsage:
					atomic.AddInt32(&calls, 1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				default:
					t.Fatalf("unexpected path %s", r.URL.Path)
				}
			}))
			store.items = map[string][]byte{"acc1": payload}
			client.cacheEnrichTotalTimeout = 80 * time.Millisecond
			client.cacheEnrichAttemptTimeout = 30 * time.Millisecond
			client.cacheEnrichRetryDelays = []time.Duration{time.Millisecond}

			started := time.Now()
			resp, _, err := client.ChatStream(context.Background(), "acc1", translate.ChatRequest{Model: "deepseek-v4.1-flash"})
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if elapsed := time.Since(started); elapsed > 600*time.Millisecond {
				t.Fatalf("fallback took %s, want bounded", elapsed)
			}
			_, usages := parseCacheTestChunks(t, string(body))
			if len(usages) != 1 {
				t.Fatalf("usage frames = %d body=%s", len(usages), body)
			}
			usage := usages[0]
			if usage["cache_read_tokens"] != float64(0) || usage["cache_write_tokens"] != float64(0) {
				t.Fatalf("fallback must keep SSE cache values: %v", usage)
			}
			if _, has := usage["source"]; has {
				t.Fatalf("fallback must not label enriched source: %v", usage)
			}
			got := int(atomic.LoadInt32(&calls))
			if tc.wantCalls > 0 {
				if got != tc.wantCalls {
					t.Fatalf("billing calls = %d, want %d", got, tc.wantCalls)
				}
			} else if got < 1 || got > defaultCacheEnrichAttempts {
				t.Fatalf("billing calls = %d, want within 1..%d", got, defaultCacheEnrichAttempts)
			}
		})
	}
}

func TestTraeSessionCacheEnrichmentFallsBackOnTimeout(t *testing.T) {
	payload := cacheTestPayload(t)
	var calls int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathModels:
			_ = json.NewEncoder(w).Encode(map[string]any{"config_info_list": []map[string]any{{
				"config_name": "deepseek-v4.1-flash", "display_config": map[string]any{"display_name": "DS"},
			}}})
		case pathChat:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, cacheTestSSE("sess-timeout", "deepseek-v4.1-flash", cacheTestZeroUsage(4035, 11)))
		case pathSessionUsage:
			atomic.AddInt32(&calls, 1)
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	store.items = map[string][]byte{"acc1": payload}
	client.cacheEnrichTotalTimeout = 60 * time.Millisecond
	client.cacheEnrichAttemptTimeout = 25 * time.Millisecond
	client.cacheEnrichRetryDelays = []time.Duration{time.Millisecond}

	started := time.Now()
	out, err := client.ChatNonStream(context.Background(), "acc1", translate.ChatRequest{Model: "deepseek-v4.1-flash"})
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(started)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("timeout fallback took %s, want bounded", elapsed)
	}
	if out.CacheReadTokens == nil || *out.CacheReadTokens != 0 || out.CacheWriteTokens == nil || *out.CacheWriteTokens != 0 {
		t.Fatalf("timeout must keep SSE cache values: %+v", out)
	}
	if out.UsageSource != "upstream" {
		t.Fatalf("usage source = %q, want upstream", out.UsageSource)
	}
	got := int(atomic.LoadInt32(&calls))
	if got < 1 || got > defaultCacheEnrichAttempts {
		t.Fatalf("billing calls = %d, want within 1..%d", got, defaultCacheEnrichAttempts)
	}
}

func TestTraeSessionCacheEnrichmentSkipsWhenNotNeeded(t *testing.T) {
	cases := []struct {
		name      string
		sessionID string
		usage     map[string]any
		env       string
		wantCalls int
		wantRead  *int
	}{
		{
			name: "positive cache read", sessionID: "sess-skip",
			usage:    map[string]any{"prompt_tokens": 100, "completion_tokens": 5, "cache_read_input_tokens": 64, "cache_creation_input_tokens": 0},
			wantRead: intPtrTest(64),
		},
		{
			name: "positive cache write", sessionID: "sess-skip",
			usage:    map[string]any{"prompt_tokens": 100, "completion_tokens": 5, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 7},
			wantRead: intPtrTest(0),
		},
		{
			name: "missing session id", sessionID: "",
			usage:    cacheTestZeroUsage(100, 5),
			wantRead: intPtrTest(0),
		},
		{
			name: "missing usage", sessionID: "sess-skip", usage: nil, wantRead: nil,
		},
		{
			name: "zero prompt", sessionID: "sess-skip",
			usage:    cacheTestZeroUsage(0, 0),
			wantRead: intPtrTest(0),
		},
		{
			name: "disabled by env", sessionID: "sess-skip", usage: cacheTestZeroUsage(100, 5),
			env: "0", wantRead: intPtrTest(0),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env != "" {
				t.Setenv(cacheEnrichDisableEnv, tc.env)
			}
			payload := cacheTestPayload(t)
			billing := &billingRecorder{}
			client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case pathModels:
					_ = json.NewEncoder(w).Encode(map[string]any{"config_info_list": []map[string]any{{
						"config_name": "deepseek-v4.1-flash", "display_config": map[string]any{"display_name": "DS"},
					}}})
				case pathChat:
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, cacheTestSSE(tc.sessionID, "deepseek-v4.1-flash", tc.usage))
				case pathSessionUsage:
					billing.add(captureBillingRequest(r))
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, cacheTestBillingJSON("sess-skip", 100, 5, 64, 0))
				default:
					t.Fatalf("unexpected path %s", r.URL.Path)
				}
			}))
			store.items = map[string][]byte{"acc1": payload}
			out, err := client.ChatNonStream(context.Background(), "acc1", translate.ChatRequest{Model: "deepseek-v4.1-flash"})
			if err != nil {
				t.Fatal(err)
			}
			if billing.count() != 0 {
				t.Fatalf("billing calls = %d, want 0", billing.count())
			}
			if tc.wantRead == nil {
				if out.CacheReadTokens != nil {
					t.Fatalf("cache read = %v, want nil", *out.CacheReadTokens)
				}
			} else if out.CacheReadTokens == nil || *out.CacheReadTokens != *tc.wantRead {
				t.Fatalf("cache read = %v, want %d", out.CacheReadTokens, *tc.wantRead)
			}
			if out.UsageSource != "upstream" && !(tc.wantRead == nil && out.UsageSource == "") {
				t.Fatalf("usage source = %q, want upstream", out.UsageSource)
			}
		})
	}
}

func intPtrTest(v int) *int { return &v }

func TestTraeSessionCacheEnrichmentStreamSkipsWhenNotNeeded(t *testing.T) {
	cases := []struct {
		name      string
		sessionID string
		usage     map[string]any
	}{
		{
			name: "positive cache read", sessionID: "sess-skip-stream",
			usage: map[string]any{"prompt_tokens": 100, "completion_tokens": 5, "cache_read_input_tokens": 64},
		},
		{
			name: "missing session id", sessionID: "",
			usage: cacheTestZeroUsage(100, 5),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := cacheTestPayload(t)
			var calls int32
			client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case pathModels:
					_ = json.NewEncoder(w).Encode(map[string]any{"config_info_list": []map[string]any{{
						"config_name": "deepseek-v4.1-flash", "display_config": map[string]any{"display_name": "DS"},
					}}})
				case pathChat:
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, cacheTestSSE(tc.sessionID, "deepseek-v4.1-flash", tc.usage))
				case pathSessionUsage:
					atomic.AddInt32(&calls, 1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, cacheTestBillingJSON(tc.sessionID, 100, 5, 64, 0))
				default:
					t.Fatalf("unexpected path %s", r.URL.Path)
				}
			}))
			store.items = map[string][]byte{"acc1": payload}
			resp, _, err := client.ChatStream(context.Background(), "acc1", translate.ChatRequest{Model: "deepseek-v4.1-flash"})
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if atomic.LoadInt32(&calls) != 0 {
				t.Fatalf("billing calls = %d, want 0", calls)
			}
			_, usages := parseCacheTestChunks(t, string(body))
			if len(usages) != 1 {
				t.Fatalf("usage frames = %d body=%s", len(usages), body)
			}
			if _, has := usages[0]["source"]; has {
				t.Fatalf("skipped stream must not label enriched source: %v", usages[0])
			}
		})
	}
}

func TestTraeSessionCacheEnrichmentContextCancellation(t *testing.T) {
	payload := cacheTestPayload(t)
	credential, err := DecodeCredential(payload)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	var calls int32
	client, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathSessionUsage {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		atomic.AddInt32(&calls, 1)
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	client.cacheEnrichTotalTimeout = 2 * time.Second
	client.cacheEnrichAttemptTimeout = 2 * time.Second

	// Pre-canceled context: no billing call at all.
	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	enricher := client.newSessionUsageEnricher(canceledCtx, client.http, credential, "acc1")
	if _, ok := enricher.enrich("sess-cancel", 100, 5); ok {
		t.Fatal("canceled context must not enrich")
	}
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatalf("canceled context made %d billing calls", calls)
	}

	// Cancel while the billing request is in flight.
	ctx, cancel := context.WithCancel(context.Background())
	enricher = client.newSessionUsageEnricher(ctx, client.http, credential, "acc1")
	done := make(chan bool, 1)
	go func() {
		_, ok := enricher.enrich("sess-cancel", 100, 5)
		done <- ok
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("billing request did not start")
	}
	cancel()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("canceled enrichment must fail closed")
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("enrichment ignored context cancellation")
	}
}

func TestTraeSessionCacheEnrichmentStreamContextCancelSkipsBilling(t *testing.T) {
	payload := cacheTestPayload(t)
	chatStarted := make(chan struct{})
	var billingCalls int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathModels:
			_ = json.NewEncoder(w).Encode(map[string]any{"config_info_list": []map[string]any{{
				"config_name": "deepseek-v4.1-flash", "display_config": map[string]any{"display_name": "DS"},
			}}})
		case pathChat:
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			_, _ = io.WriteString(w, "event: metadata\ndata: {\"model\":\"deepseek-v4.1-flash\",\"session_id\":\"sess-cancel-stream\"}\n\n")
			_, _ = io.WriteString(w, "event: output\ndata: {\"response\":\"partial\"}\n\n")
			flusher.Flush()
			close(chatStarted)
			<-r.Context().Done()
		case pathSessionUsage:
			atomic.AddInt32(&billingCalls, 1)
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	store.items = map[string][]byte{"acc1": payload}

	ctx, cancel := context.WithCancel(context.Background())
	resp, _, err := client.ChatStream(ctx, "acc1", translate.ChatRequest{Model: "deepseek-v4.1-flash"})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	reader := bufio.NewReader(resp.Body)
	for {
		line, err := reader.ReadString('\n')
		if strings.Contains(line, `"content":"partial"`) {
			break
		}
		if err != nil {
			cancel()
			t.Fatalf("content did not arrive: %v", err)
		}
	}
	cancel()
	_ = resp.Body.Close()
	_, _ = io.ReadAll(reader)
	select {
	case <-chatStarted:
	case <-time.After(time.Second):
		t.Fatal("chat upstream did not start")
	}
	time.Sleep(20 * time.Millisecond)
	if atomic.LoadInt32(&billingCalls) != 0 {
		t.Fatalf("canceled stream made %d billing calls", billingCalls)
	}
}

func TestTraeSessionCacheEnrichmentConcurrentRequests(t *testing.T) {
	payload := cacheTestPayload(t)
	var seq int64
	var mu sync.Mutex
	expected := map[string]sessionCacheTokens{}
	var billingCalls int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathModels:
			_ = json.NewEncoder(w).Encode(map[string]any{"config_info_list": []map[string]any{{
				"config_name": "glm-5.2", "display_config": map[string]any{"display_name": "GLM"},
			}}})
		case pathChat:
			n := atomic.AddInt64(&seq, 1)
			model := fmt.Sprintf("m-%d", n)
			sid := fmt.Sprintf("sess-%d", n)
			prompt := int(1000 + n)
			completion := 5
			read := int(n * 100)
			mu.Lock()
			expected[sid] = sessionCacheTokens{Read: read, Write: int(n)}
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, cacheTestSSE(sid, model, cacheTestZeroUsage(prompt, completion)))
		case pathSessionUsage:
			atomic.AddInt32(&billingCalls, 1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			sid, _ := body["session_id"].(string)
			mu.Lock()
			tokens, ok := expected[sid]
			mu.Unlock()
			if !ok {
				t.Fatalf("unknown billing session %q", sid)
			}
			var n int
			_, _ = fmt.Sscanf(sid, "sess-%d", &n)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, cacheTestBillingJSON(sid, 1000+n, 5, tokens.Read, tokens.Write))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	store.items = map[string][]byte{"acc1": payload}

	const workers = 8
	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, _, err := client.ChatStream(context.Background(), "acc1", translate.ChatRequest{Model: "glm-5.2"})
			if err != nil {
				errCh <- err
				return
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				errCh <- err
				return
			}
			_, usages := parseCacheTestChunks(t, string(body))
			if len(usages) != 1 {
				errCh <- fmt.Errorf("usage frames=%d body=%s", len(usages), body)
				return
			}
			model, _ := parseCacheTestChunksModel(body)
			var n int
			if _, err := fmt.Sscanf(model, "m-%d", &n); err != nil || n < 1 {
				errCh <- fmt.Errorf("model %q: %v", model, err)
				return
			}
			usage := usages[0]
			if usage["prompt_tokens"] != float64(1000+n) || usage["cache_read_tokens"] != float64(n*100) ||
				usage["cache_write_tokens"] != float64(n) || usage["source"] != sessionUsageSource {
				errCh <- fmt.Errorf("model %s usage mismatch: %v", model, usage)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := atomic.LoadInt32(&billingCalls); got != workers {
		t.Fatalf("billing calls = %d, want %d", got, workers)
	}
}

func parseCacheTestChunksModel(body []byte) (string, error) {
	var model string
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if json.Unmarshal([]byte(payload), &chunk) == nil {
			if m, _ := chunk["model"].(string); m != "" {
				model = m
			}
		}
	}
	return model, nil
}
