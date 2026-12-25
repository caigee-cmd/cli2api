package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInferenceHandlersInvokeOnRequestHook(t *testing.T) {
	cases := []struct {
		name string
		path string
		call func(*Handler, http.ResponseWriter, *http.Request)
	}{
		{name: "chat", path: "/v1/chat/completions", call: (*Handler).HandleChatCompletions},
		{name: "messages", path: "/v1/messages", call: (*Handler).HandleAnthropicMessages},
		{name: "responses", path: "/v1/responses", call: (*Handler).HandleResponses},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			h := &Handler{OnRequest: func() { calls++ }}
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader("not-json"))
			tc.call(h, httptest.NewRecorder(), req)
			if calls != 1 {
				t.Fatalf("POST hook calls=%d want 1", calls)
			}
			req = httptest.NewRequest(http.MethodGet, tc.path, nil)
			tc.call(h, httptest.NewRecorder(), req)
			if calls != 1 {
				t.Fatalf("GET must not record inference activity, calls=%d", calls)
			}
		})
	}
}
