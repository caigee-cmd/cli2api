package custom

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	// Install the production Spec+Hooks seam exactly as app.New does; without
	// it PrepareLive is a no-op and this test misses force_stream regressions.
	_ "github.com/caigee-cmd/cli2api/internal/adapters/openaicompat"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestChatNonStreamRawKeepsUnknownMembersAndStreamFalse(t *testing.T) {
	var upstream map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &upstream)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-up","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop","logprobs":null}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3},"service_tier":"scale","x_vendor":{"trace":"keep-me"}}`)
	}))
	defer server.Close()

	client, accountID, _ := newTestClient(Credential{APIKey: "k", BaseURL: server.URL, Protocol: ProtocolOpenAI})
	raw := json.RawMessage(`{"model":"client-model","stream":true,"messages":[{"role":"user","content":"hi"}],"x_unknown":{"keep":true}}`)
	body, _, err := client.ChatNonStreamRaw(context.Background(), accountID, raw, translate.ChatRequest{Model: "client-model"}, providers.RequestOptions{Model: "upstream-model"})
	if err != nil {
		t.Fatalf("raw non-stream: %v", err)
	}
	if got, _ := upstream["stream"].(bool); got {
		t.Fatalf("upstream stream=%v, want false", upstream["stream"])
	}
	if upstream["x_unknown"] == nil {
		t.Fatalf("unknown request member was dropped: %+v", upstream)
	}
	text := string(body)
	for _, want := range []string{`"service_tier":"scale"`, `"x_vendor"`, `"logprobs":null`} {
		if !strings.Contains(text, want) {
			t.Fatalf("raw response lost %s: %s", want, text)
		}
	}
}

func TestChatNonStreamRawRejectsSSEForNonStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[]}\n\n")
	}))
	defer server.Close()

	client, accountID, _ := newTestClient(Credential{APIKey: "k", BaseURL: server.URL, Protocol: ProtocolOpenAI})
	_, _, err := client.ChatNonStreamRaw(context.Background(), accountID, json.RawMessage(`{"model":"m","messages":[]}`), translate.ChatRequest{Model: "m"}, providers.RequestOptions{})
	if err == nil || !strings.Contains(err.Error(), "returned a stream") {
		t.Fatalf("err=%v, want stream rejection", err)
	}
}
