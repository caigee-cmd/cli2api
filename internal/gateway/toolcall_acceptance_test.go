package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type truncatedToolChat struct {
	calls int
}

func (c *truncatedToolChat) ChatNonStream(_ context.Context, _ string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	c.calls++
	return providers.ChatOutcome{
		Model: req.Model, Content: "partial answer", FinishReason: "length",
		ToolCalls: json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"README.md\"}"}}]`),
	}, nil
}

func (c *truncatedToolChat) ChatStream(context.Context, string, translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	return nil, providers.ResolvedChat{}, fmt.Errorf("unexpected stream")
}

func TestChatNonStreamTruncatedTurnDoesNotDeliverToolCalls(t *testing.T) {
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "workbuddy", Provider: "workbuddy", Region: "global", Runtime: "in_process", Models: []string{"model"}, MaxInFlight: 1})
	chat := &truncatedToolChat{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	h := &Handler{Executor: ex, Pool: pool}
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "truncated", AllowedProviders: []string{"workbuddy"}}
	body := `{"model":"workbuddy/model","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}]}`
	response := callGateway(h.HandleChatCompletions, "/v1/chat/completions", body, identity)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if chat.calls != 1 {
		t.Fatalf("adapter calls=%d", chat.calls)
	}
	var envelope struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content   any               `json:"content"`
				ToolCalls []json.RawMessage `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Choices) != 1 {
		t.Fatalf("choices=%+v", envelope.Choices)
	}
	choice := envelope.Choices[0]
	if choice.FinishReason != "length" || choice.Message.Content != "partial answer" {
		t.Fatalf("truncated answer changed: %+v", choice)
	}
	if len(choice.Message.ToolCalls) != 0 {
		t.Fatalf("truncated turn delivered tool_calls: %s", response.Body.String())
	}
}

type violatingToolChat struct {
	calls int
}

func (c *violatingToolChat) ChatNonStream(_ context.Context, _ string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	c.calls++
	return providers.ChatOutcome{Model: req.Model, Content: "no tool", FinishReason: "stop"}, nil
}

func (c *violatingToolChat) ChatStream(context.Context, string, translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	return nil, providers.ResolvedChat{}, fmt.Errorf("unexpected stream")
}

func TestToolChoiceViolationIsRecordedAsErrorNotSuccess(t *testing.T) {
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "workbuddy", Provider: "workbuddy", Region: "global", Runtime: "in_process", Models: []string{"model"}, MaxInFlight: 1})
	chat := &violatingToolChat{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	var attempts []accounts.RequestAttempt
	ex.OnAttempt = func(attempt accounts.RequestAttempt) { attempts = append(attempts, attempt) }
	h := &Handler{Executor: ex, Pool: pool}
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "violating", AllowedProviders: []string{"workbuddy"}}
	body := `{"model":"workbuddy/model","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}],"tool_choice":"required"}`
	response := callGateway(h.HandleChatCompletions, "/v1/chat/completions", body, identity)
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"code":"invalid_upstream_tool_call"`) {
		t.Fatalf("missing tool failure code: %s", response.Body.String())
	}
	if len(attempts) != 1 {
		t.Fatalf("attempts=%+v", attempts)
	}
	if attempts[0].Status != accounts.AttemptStatusError || attempts[0].ErrorKind != accounts.KindInvalidRequest {
		t.Fatalf("violating dispatch was not recorded as error: %+v", attempts[0])
	}
	item, _ := pool.ByID("workbuddy")
	if item.LastKind != "" || !item.DownUntil.IsZero() || len(item.ModelDownUntil) != 0 {
		t.Fatalf("client-side contract violation changed account health: %+v", item)
	}
}

type noCallStreamChat struct {
	calls int
}

func (c *noCallStreamChat) ChatNonStream(context.Context, string, translate.ChatRequest) (providers.ChatOutcome, error) {
	return providers.ChatOutcome{}, fmt.Errorf("unexpected non-stream")
}

func (c *noCallStreamChat) ChatStream(context.Context, string, translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	c.calls++
	body := strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"no tool"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		"data: [DONE]",
		"",
	}, "\n\n")
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, providers.ResolvedChat{}, nil
}

func TestNativeResponsesToolViolationIsRecordedAsErrorNotSuccess(t *testing.T) {
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "codex", Provider: "codex", Region: "global", Runtime: "in_process", Models: []string{"model"}, MaxInFlight: 1})
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "codex", NativeResponses: nativeRouteAdapter(func(string, *translate.NativeResponsesRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
		body := "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[]}}\n\n"
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, providers.ResolvedChat{}, nil
	})})
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	var attempts []accounts.RequestAttempt
	ex.OnAttempt = func(attempt accounts.RequestAttempt) { attempts = append(attempts, attempt) }
	h := &Handler{Executor: ex, Pool: pool}
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "native-violating", AllowedProviders: []string{"codex"}}
	body := `{"model":"codex/model","input":"hi","tools":[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"tool_choice":"required"}`
	response := callGateway(h.HandleResponses, "/v1/responses", body, identity)
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"code":"invalid_upstream_tool_call"`) {
		t.Fatalf("missing tool failure code: %s", response.Body.String())
	}
	if len(attempts) != 1 || attempts[0].Status != accounts.AttemptStatusError || attempts[0].ErrorKind != accounts.KindInvalidRequest {
		t.Fatalf("native violating dispatch was recorded as success: %+v", attempts)
	}
}

func TestNativeNonStreamRejectsTerminalEventBodyDisagreement(t *testing.T) {
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "codex", Provider: "codex", Region: "global", Runtime: "in_process", Models: []string{"model"}, MaxInFlight: 1})
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "codex", NativeResponses: nativeRouteAdapter(func(string, *translate.NativeResponsesRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
		// SSE terminal claims completion, embedded body claims incomplete and carries a tool call.
		body := `data: {"type":"response.completed","response":{"status":"incomplete","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"README.md\"}"}]}}` + "\n\n"
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, providers.ResolvedChat{}, nil
	})})
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	var attempts []accounts.RequestAttempt
	ex.OnAttempt = func(a accounts.RequestAttempt) { attempts = append(attempts, a) }
	h := &Handler{Executor: ex, Pool: pool}
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "nonstream-disagreement", AllowedProviders: []string{"codex"}}
	body := `{"model":"codex/model","input":"hi","tools":[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"tool_choice":"required"}`
	response := callGateway(h.HandleResponses, "/v1/responses", body, identity)
	if response.Code != http.StatusBadGateway {
		t.Fatalf("terminal/body disagreement was accepted: status=%d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "function_call") || strings.Contains(response.Body.String(), "call_1") {
		t.Fatalf("tool call leaked in rejection: %s", response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "invalid_upstream_tool_call") {
		t.Fatalf("rejection did not come from canonical tool validation: %s", response.Body.String())
	}
	if len(attempts) != 1 || attempts[0].Status != accounts.AttemptStatusError {
		t.Fatalf("rejected turn was recorded as success: %+v", attempts)
	}
}

func TestNativeResponsesStreamToolViolationDoesNotCoolAccount(t *testing.T) {
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "codex", Provider: "codex", Region: "global", Runtime: "in_process", Models: []string{"model"}, MaxInFlight: 1})
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "codex", NativeResponses: nativeRouteAdapter(func(string, *translate.NativeResponsesRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
		body := "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[]}}\n\n"
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, providers.ResolvedChat{}, nil
	})})
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	var attempts []accounts.RequestAttempt
	ex.OnAttempt = func(attempt accounts.RequestAttempt) { attempts = append(attempts, attempt) }
	h := &Handler{Executor: ex, Pool: pool}
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "native-stream-violating", AllowedProviders: []string{"codex"}}
	body := `{"model":"codex/model","stream":true,"input":"hi","tools":[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"tool_choice":"required"}`
	response := callGateway(h.HandleResponses, "/v1/responses", body, identity)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	frames := parseClientSSE(response.Body.String())
	if len(frames) != 1 || frames[0].Event != "error" {
		t.Fatalf("stream failure wrote %d frames: %s", len(frames), response.Body.String())
	}
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(frames[0].Data), &payload); err != nil {
		t.Fatalf("stream error payload: %v (%q)", err, frames[0].Data)
	}
	if payload.Error.Code != "invalid_upstream_tool_call" {
		t.Fatalf("code=%q body=%s", payload.Error.Code, response.Body.String())
	}
	if len(attempts) != 1 || attempts[0].Status != accounts.AttemptStatusError || attempts[0].ErrorKind != accounts.KindInvalidRequest {
		t.Fatalf("stream violation attempts=%+v", attempts)
	}
	item, _ := pool.ByID("codex")
	if item.LastKind != "" || !item.DownUntil.IsZero() || len(item.ModelDownUntil) != 0 {
		t.Fatalf("stream tool violation changed account health: %+v", item)
	}
}

func TestCompatibilityStreamsWriteToolFailureTerminalOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		path    string
		body    string
		handler func(*Handler) http.HandlerFunc
	}{
		{
			name: "messages", path: "/v1/messages",
			body:    `{"model":"workbuddy/model","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"read_file","input_schema":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"tool_choice":{"type":"any"}}`,
			handler: func(h *Handler) http.HandlerFunc { return h.HandleAnthropicMessages },
		},
		{
			name: "responses", path: "/v1/responses",
			body:    `{"model":"workbuddy/model","stream":true,"input":"hi","tools":[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"tool_choice":"required"}`,
			handler: func(h *Handler) http.HandlerFunc { return h.HandleResponses },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := executor.NewPool(nil, nil)
			pool.Upsert(executor.Item{ID: "workbuddy", Provider: "workbuddy", Region: "global", Runtime: "in_process", Models: []string{"model"}, MaxInFlight: 1})
			chat := &noCallStreamChat{}
			registry := providers.NewRegistry()
			registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
			ex := executor.NewChatExecutor(pool, "")
			ex.Providers = registry
			h := &Handler{Executor: ex, Pool: pool}
			identity := auth.Identity{Kind: auth.KindKey, KeyID: "stream-" + tc.name, AllowedProviders: []string{"workbuddy"}}
			response := callGateway(tc.handler(h), tc.path, tc.body, identity)
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			if chat.calls != 1 {
				t.Fatalf("adapter calls=%d", chat.calls)
			}
			if count := strings.Count(response.Body.String(), "event: error\n"); count != 1 {
				t.Fatalf("failure terminal written %d times: %s", count, response.Body.String())
			}
		})
	}
}
