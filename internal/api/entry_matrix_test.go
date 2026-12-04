package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/endpoint"
)

// The three public protocols share one entry rule: one JSON object followed by
// EOF. Rejections must also be visible in the request log, not only in the
// response body.
func TestEntryBodyMatrixRejectsTrailingJSONAndLogs(t *testing.T) {
	cases := []struct {
		name string
		path string
		body string
	}{
		{
			name: "chat trailing object",
			path: endpoint.ChatCompletionsPath,
			body: `{"model":"glm-5.2","messages":[{"role":"user","content":"hello"}]}{"extra":true}`,
		},
		{
			name: "messages trailing object",
			path: endpoint.MessagesPath,
			body: `{"model":"glm-5.2","max_tokens":32,"messages":[{"role":"user","content":"hello"}]}{"extra":true}`,
		},
		{
			name: "responses trailing object",
			path: endpoint.ResponsesPath,
			body: `{"model":"glm-5.2","input":"hello"}{"extra":true}`,
		},
		{
			name: "chat truncated body",
			path: endpoint.ChatCompletionsPath,
			body: `{"model":"glm-5.2"`,
		},
		{
			name: "messages truncated body",
			path: endpoint.MessagesPath,
			body: `{"model":"glm-5.2","max_tokens":32`,
		},
		{
			name: "responses truncated body",
			path: endpoint.ResponsesPath,
			body: `{"model":"glm-5.2","input":"hello"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := newS01HTTPServer(t)
			response := serveS01(t, server, http.MethodPost, tc.path, tc.body, "secret")
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
			}
			if strings.Contains(response.Body.String(), "extra") {
				t.Fatalf("rejection leaked parser detail: %s", response.Body.String())
			}
			requestID := response.Header().Get("X-Request-Id")
			if requestID == "" {
				t.Fatal("rejection did not expose a request id")
			}
			entry := waitForRequestLog(t, server.Recorder.Store(), requestID, accounts.RequestStatusError)
			if entry.ErrorKind != accounts.KindInvalidRequest {
				t.Fatalf("rejection log = %+v", entry)
			}
		})
	}
}
