package translate_test

import (
	"encoding/json"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/codec"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestParseChatOverlaysIRKeepsUnknownFields(t *testing.T) {
	body := []byte(`{
		"model":"m",
		"messages":[{"role":"user","content":"x"}],
		"stream":true,
		"top_k":8,
		"max_tokens":32,
		"enable_thinking":true
	}`)
	got, err := translate.ParseChat(body)
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != "m" || !got.Stream || string(got.MaxTokens) != "32" {
		t.Fatalf("IR overlay missing: %+v max=%s", got, got.MaxTokens)
	}
	if string(got.TopK) != "8" {
		t.Fatalf("top_k dropped: %s", got.TopK)
	}
	if got.EnableThinking == nil || !*got.EnableThinking {
		t.Fatalf("enable_thinking dropped: %v", got.EnableThinking)
	}
}

func TestParseChatRejectsBadJSON(t *testing.T) {
	if _, err := translate.ParseChat([]byte(`not-json`)); err == nil {
		t.Fatal("expected error")
	}
}

func TestChatRequestFromIRRoundTrip(t *testing.T) {
	body := []byte(`{
		"model":"m",
		"stream":false,
		"messages":[{"role":"user","content":"hi"}],
		"max_completion_tokens":64,
		"temperature":0.2,
		"tool_choice":"auto",
		"vendor_x":1
	}`)
	irReq, err := codec.DecodeChat(body)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := irReq.Extras["vendor_x"]; !ok {
		t.Fatal("vendor extras dropped")
	}
	got := translate.ChatRequestFromIR(irReq)
	if got.Model != "m" || got.Stream || len(got.Messages) != 1 {
		t.Fatalf("got=%+v", got)
	}
	if string(got.MaxCompletionTokens) != "64" {
		t.Fatalf("max_completion_tokens=%s", got.MaxCompletionTokens)
	}
}

func TestParseMessagesOverlaysIR(t *testing.T) {
	body := []byte(`{"model":"claude","max_tokens":100,"stream":true,"system":"s","messages":[{"role":"user","content":"hi"}]}`)
	got, err := translate.ParseMessages(body)
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != "claude" || !got.Stream || string(got.MaxTokens) != "100" {
		t.Fatalf("got=%+v", got)
	}
	if len(got.System) == 0 {
		t.Fatal("system dropped")
	}
}

func TestParseMessagesEnvelopeCarriesWireAndSession(t *testing.T) {
	body := []byte(`{"model":"claude","max_tokens":32,"messages":[{"role":"user","content":"hi"}],"session_id":"top-session","prompt_cache_key":"pck","conversation":{"id":"conv"},"metadata":{"session_id":"nested"}}`)
	envelope, err := translate.ParseMessagesEnvelope(body)
	if err != nil {
		t.Fatal(err)
	}
	if envelope.Request.Model != "claude" || len(envelope.Request.Messages) != 1 || string(envelope.Request.MaxTokens) != "32" {
		t.Fatalf("request = %+v", envelope.Request)
	}
	if envelope.Session.SessionID != "top-session" || envelope.Session.PromptCacheKey != "pck" {
		t.Fatalf("session aliases = %+v", envelope.Session)
	}
	if string(envelope.Session.Conversation) != `{"id":"conv"}` {
		t.Fatalf("conversation = %s", envelope.Session.Conversation)
	}
	if string(envelope.Session.Metadata) != `{"session_id":"nested"}` {
		t.Fatalf("metadata = %s", envelope.Session.Metadata)
	}
}

func TestParseResponsesOverlaysIRKeepsUnknown(t *testing.T) {
	body := []byte(`{
		"model":"m",
		"input":"hi",
		"stream":true,
		"max_output_tokens":64,
		"instructions":"x",
		"x_future":{"n":[1, 2.50]}
	}`)
	got, err := translate.ParseResponses(body)
	if err != nil {
		t.Fatal(err)
	}
	if got.Model() != "m" || !got.Stream() {
		t.Fatalf("model=%q stream=%v", got.Model(), got.Stream())
	}
	fields := got.Fields()
	if string(fields["max_output_tokens"]) != "64" {
		t.Fatalf("max_output_tokens=%s", fields["max_output_tokens"])
	}
	if string(fields["x_future"]) != `{"n":[1, 2.50]}` {
		t.Fatalf("unknown rewritten: %s", fields["x_future"])
	}
	if string(fields["instructions"]) != `"x"` {
		t.Fatalf("instructions=%s", fields["instructions"])
	}
}

func TestParseResponsesRejectsBadJSON(t *testing.T) {
	if _, err := translate.ParseResponses([]byte(`not-json`)); err == nil {
		t.Fatal("expected error")
	}
}

func TestParseChatMatchesLegacyUnmarshalShape(t *testing.T) {
	body := []byte(`{
		"model":"glm-5.3",
		"stream":true,
		"messages":[{"role":"user","content":"hi"}],
		"tools":[{"type":"function","function":{"name":"x"}}],
		"reasoning_effort":"high",
		"max_tokens":128,
		"parallel_tool_calls":false
	}`)
	got, err := translate.ParseChat(body)
	if err != nil {
		t.Fatal(err)
	}
	var want translate.ChatRequest
	if err := json.Unmarshal(body, &want); err != nil {
		t.Fatal(err)
	}
	if got.Model != want.Model || got.Stream != want.Stream || len(got.Messages) != len(want.Messages) {
		t.Fatalf("got=%+v want=%+v", got, want)
	}
	if got.ParallelToolCalls == nil || *got.ParallelToolCalls != false {
		t.Fatalf("parallel_tool_calls=%v", got.ParallelToolCalls)
	}
}
