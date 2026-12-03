package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/executor"
	applogs "github.com/caigee-cmd/cli2api/internal/logs"
)

func TestUnsupportedResponsesRequestFinishesLogAndReleasesKey(t *testing.T) {
	store := &recordingRequestStore{}
	recorder := applogs.NewRequestRecorder(store)
	t.Cleanup(recorder.Close)
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "chat-only", Provider: "qoder", Region: "global", Models: []string{"mock"}})
	h := &Handler{Executor: executor.NewChatExecutor(pool, ""), Pool: pool, Recorder: recorder, KeyLimits: &KeyInFlight{}}
	id := auth.Identity{Kind: auth.KindKey, KeyID: "limited", MaxInFlight: 1}
	response := callGateway(h.HandleResponses, "/v1/responses", `{"model":"qoder/mock","stream":true,"input":[{"type":"input_file","file_id":"fixture"}]}`, id)
	requestID := response.Header().Get("X-Request-Id")
	if response.Code != http.StatusBadRequest || requestID == "" || response.Header().Get("Content-Type") != "application/json" || !strings.Contains(response.Body.String(), `"code":"unsupported_request"`) {
		t.Fatalf("unsupported request response: %d %v %s", response.Code, response.Header(), response.Body.String())
	}
	if !h.KeyLimits.acquire(id) {
		t.Fatal("unsupported request did not release the Key slot")
	}
	h.KeyLimits.release(id)
	recorder.Close() // Wait for queued Start/Finish writes.
	if len(store.updates) != 2 {
		t.Fatalf("want one Start and one Finish, got %+v", store.updates)
	}
	started, finished := store.updates[0], store.updates[1]
	if started.ID != requestID || started.Status != accounts.RequestStatusStarted || started.APIKeyID != id.KeyID {
		t.Fatalf("unexpected Start: %+v", started)
	}
	if finished.ID != requestID || finished.Status != accounts.RequestStatusError || finished.FinishedAt == nil || finished.ErrorKind != accounts.KindInvalidRequest || finished.ErrorCode != "unsupported_request" || finished.AccountID != "" || finished.AttemptCount != 0 {
		t.Fatalf("unexpected Finish: %+v", finished)
	}
}

func TestRelayOpenAIStreamDoneSurvivesUsageReplacement(t *testing.T) {
	body := strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"hi"}}]}`,
		"",
		`data: {"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		`data: [DONE]`,
		"",
	}, "\n")
	recorder := httptest.NewRecorder()
	stats, err := RelayOpenAIStream(recorder, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if !stats.SawDone || !strings.Contains(recorder.Body.String(), "[DONE]") {
		t.Fatalf("stats=%+v body=%s", stats, recorder.Body.String())
	}
}

func TestStreamLogStatusKeepsCompletedDisconnectSuccessful(t *testing.T) {
	disconnect := &StreamRelayWriteError{err: errors.New("client closed")}
	if got := streamLogStatus(disconnect, StreamRelayStats{DownstreamDone: true}, true); got != accounts.RequestStatusOK {
		t.Fatalf("completed disconnect status=%s", got)
	}
	if got := streamLogStatus(context.Canceled, StreamRelayStats{DownstreamDone: true}, false); got != accounts.RequestStatusOK {
		t.Fatalf("completed context cancel status=%s", got)
	}
	if got := streamLogStatus(context.Canceled, StreamRelayStats{}, true); got != accounts.RequestStatusCanceled {
		t.Fatalf("mid-stream cancel status=%s", got)
	}
	if got := streamLogStatus(errors.New("upstream reset"), StreamRelayStats{DownstreamDone: true}, false); got != accounts.RequestStatusError {
		t.Fatalf("upstream failure status=%s", got)
	}
	if got := streamLogStatus(nil, StreamRelayStats{}, false); got != accounts.RequestStatusOK {
		t.Fatalf("clean stream status=%s", got)
	}
}

func TestResponsesResponseMapsLengthToIncomplete(t *testing.T) {
	response := responsesResponse("req", "model", "", "reasoning", nil, 10, 32, "length", nil, nil, nil, nil)
	if response["status"] != "incomplete" {
		t.Fatalf("status=%v", response["status"])
	}
	details := response["incomplete_details"].(map[string]any)
	if details["reason"] != "max_output_tokens" {
		t.Fatalf("details=%#v", details)
	}
	if responsesRequestStatus("length") != "incomplete" || responsesRequestStatus("stop") != "ok" {
		t.Fatal("request status mapping changed")
	}
}

func TestRelayResponsesStreamEmitsIncomplete(t *testing.T) {
	upstream := strings.NewReader("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thinking\"}}]}\n\n" +
		"data: {\"choices\":[{\"finish_reason\":\"length\"}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":32}}\n\n" +
		"data: [DONE]\n\n")
	var output strings.Builder
	stats, err := RelayResponsesStream(&output, upstream, "req", "model", nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats.FinishReason != "length" {
		t.Fatalf("finish reason=%q", stats.FinishReason)
	}
	body := output.String()
	if !strings.Contains(body, "event: response.incomplete") || strings.Contains(body, "event: response.completed") {
		t.Fatalf("wrong terminal event:\n%s", body)
	}
	var terminal map[string]any
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var event map[string]any
		if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event) == nil && event["type"] == "response.incomplete" {
			terminal = event
		}
	}
	if terminal == nil {
		t.Fatal("missing response.incomplete payload")
	}
	response := terminal["response"].(map[string]any)
	if response["status"] != "incomplete" || response["incomplete_details"].(map[string]any)["reason"] != "max_output_tokens" {
		t.Fatalf("response=%#v", response)
	}
}
func TestResponsesUsagePreservesCachedInputTokens(t *testing.T) {
	zero := 0
	read := 64
	cached := 48

	withoutCache := responsesUsage(100, 20, nil, nil, nil, nil)
	if _, ok := withoutCache["input_tokens_details"]; ok {
		t.Fatalf("missing cache usage must not be fabricated: %#v", withoutCache)
	}

	withZero := responsesUsage(100, 20, &zero, nil, nil, nil)
	zeroDetails := withZero["input_tokens_details"].(map[string]any)
	if zeroDetails["cached_tokens"] != 0 {
		t.Fatalf("explicit zero cache usage was lost: %#v", withZero)
	}

	withFallback := responsesUsage(100, 20, nil, nil, &cached, nil)
	fallbackDetails := withFallback["input_tokens_details"].(map[string]any)
	if fallbackDetails["cached_tokens"] != 48 {
		t.Fatalf("cached token fallback mismatch: %#v", withFallback)
	}

	withTopLevel := responsesUsage(100, 20, &read, nil, &cached, nil)
	topLevelDetails := withTopLevel["input_tokens_details"].(map[string]any)
	if topLevelDetails["cached_tokens"] != 64 {
		t.Fatalf("cache_read_tokens must win: %#v", withTopLevel)
	}
	if withTopLevel["total_tokens"] != 120 {
		t.Fatalf("cached input must not be added twice: %#v", withTopLevel)
	}

	write := 12
	reasoning := 7
	withWrite := responsesUsage(100, 20, &read, &write, nil, &reasoning)
	writeDetails := withWrite["input_tokens_details"].(map[string]any)
	if writeDetails["cache_write_tokens"] != 12 || writeDetails["cached_tokens"] != 64 {
		t.Fatalf("cache write details mismatch: %#v", writeDetails)
	}
	outputDetails := withWrite["output_tokens_details"].(map[string]any)
	if outputDetails["reasoning_tokens"] != 7 {
		t.Fatalf("reasoning tokens mismatch: %#v", outputDetails)
	}
}

func TestResponsesTerminalReasons(t *testing.T) {
	for reason, wantDetail := range map[string]string{
		"max_tokens":                    "max_output_tokens",
		"max_output_tokens":             "max_output_tokens",
		"refusal":                       "content_filter",
		"content_filter":                "content_filter",
		"model_context_window_exceeded": "model_context_window_exceeded",
		"context_window_exceeded":       "model_context_window_exceeded",
	} {
		terminal := responsesTerminalForFinishReason(reason)
		if terminal.status != "incomplete" {
			t.Fatalf("%s status=%s", reason, terminal.status)
		}
		if terminal.incompleteDetails["reason"] != wantDetail {
			t.Fatalf("%s detail=%v want %s", reason, terminal.incompleteDetails, wantDetail)
		}
	}
}

func TestRelayOpenAIStreamSalvagesFinishReasonWithoutDone(t *testing.T) {
	stream := "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
	rec := httptest.NewRecorder()
	stats, err := RelayOpenAIStream(rec, strings.NewReader(stream))
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !stats.SawDone {
		t.Fatalf("expected SawDone=true")
	}
	if !strings.Contains(rec.Body.String(), "data: [DONE]") {
		t.Fatalf("expected data: [DONE] in output: %s", rec.Body.String())
	}
}

func TestParseStreamUsageLineCacheReadFallback(t *testing.T) {
	for _, test := range []struct {
		name  string
		usage string
		want  *int
	}{
		{name: "detail only", usage: `"prompt_tokens_details":{"cached_tokens":2176}`, want: ptrInt(2176)},
		{name: "explicit zero", usage: `"prompt_tokens_details":{"cached_tokens":0}`, want: ptrInt(0)},
		{name: "top-level wins", usage: `"cache_read_tokens":12,"prompt_tokens_details":{"cached_tokens":2176}`, want: ptrInt(12)},
		{name: "prompt cache hit tokens", usage: `"prompt_cache_hit_tokens":80`, want: ptrInt(80)},
		{name: "cache read input tokens", usage: `"cache_read_input_tokens":64`, want: ptrInt(64)},
		{name: "input tokens details", usage: `"input_tokens_details":{"cached_tokens":32}`, want: ptrInt(32)},
		{name: "cached content token count", usage: `"cached_content_token_count":16`, want: ptrInt(16)},
		{name: "unknown stays absent", usage: `"prompt_tokens":16`, want: nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			stats, ok := ParseStreamUsageLine(`data: {"usage":{` + test.usage + `}}`)
			if !ok {
				t.Fatal("usage not parsed")
			}
			if test.want == nil {
				if stats.CacheReadTokens != nil {
					t.Fatalf("fabricated cache read: %v", *stats.CacheReadTokens)
				}
				return
			}
			if stats.CacheReadTokens == nil || *stats.CacheReadTokens != *test.want {
				t.Fatalf("cache read = %v, want %d", stats.CacheReadTokens, *test.want)
			}
		})
	}
}

func TestDecodeOpenAIToolCallsNormalizesInvalidArguments(t *testing.T) {
	calls := decodeOpenAIToolCalls(json.RawMessage(`[
		{"id":"call_bad","function":{"name":"mcp__fastctx__read","arguments":"{\"path\":\"x\",\"error_retry:: 240}"}},
		{"id":"call_good","function":{"name":"mcp__fastctx__grep","arguments":"{\"pattern\":\"x\"}"}}
	]`))
	if len(calls) != 2 {
		t.Fatalf("calls=%#v", calls)
	}
	if calls[0].ID != "call_bad" || calls[0].Arguments != `{"path":"x"}` {
		t.Fatalf("bad call was not normalized: %#v", calls[0])
	}
	if calls[1].Arguments != `{"pattern":"x"}` {
		t.Fatalf("good call changed: %#v", calls[1])
	}
}

func TestRelayResponsesStreamNormalizesInvalidToolArguments(t *testing.T) {
	upstream := strings.NewReader(
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_bad","function":{"name":"mcp__fastctx__read","arguments":"{\"path\":\"x\",\"error_retry:: 240}"}}]}}]}` + "\n\n" +
			`data: {"choices":[{"finish_reason":"tool_calls"}]}` + "\n\n" +
			"data: [DONE]\n\n",
	)
	var output strings.Builder
	stats, err := RelayResponsesStream(&output, upstream, "req", "model", nil)
	if err != nil {
		t.Fatalf("error=%v", err)
	}
	body := output.String()
	for _, event := range []string{
		"event: response.function_call_arguments.done",
		"event: response.output_item.done",
		"event: response.completed",
	} {
		if !strings.Contains(body, event) {
			t.Fatalf("missing %q in:\n%s", event, body)
		}
	}
	if strings.Contains(body, "error_retry") {
		t.Fatalf("garbage arguments leaked into the stream:\n%s", body)
	}
	if stats.FinishReason != "tool_calls" {
		t.Fatalf("finish reason=%q", stats.FinishReason)
	}
}
