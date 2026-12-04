package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/endpoint"
	appupdate "github.com/caigee-cmd/cli2api/internal/update"
)

// An early rejection must carry the protocol dialect of its endpoint and the
// entry-allocated request id before any handler runs.
func TestEarlyRejectionKeepsProtocolShapeAndRequestID(t *testing.T) {
	for _, tc := range []struct {
		name      string
		path      string
		wantKeys  []string
		wantTypes []string
	}{
		{"messages", endpoint.MessagesPath, []string{"type", "error"}, []string{"invalid_request_error"}},
		{"chat", endpoint.ChatCompletionsPath, []string{"message", "type", "code"}, nil},
		{"responses", endpoint.ResponsesPath, []string{"message", "type", "code"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			update := &appupdate.Coordinator{}
			update.Maintenance.Store(true)
			s := New(Server{
				Update:    update,
				RequestID: func() string { return "req-entry-1" },
			})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{}`))
			s.Handler().ServeHTTP(rec, req)

			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d", rec.Code)
			}
			if got := rec.Header().Get("X-Request-Id"); got != "req-entry-1" {
				t.Fatalf("X-Request-Id = %q", got)
			}
			if got := rec.Header().Get("request-id"); got != "req-entry-1" {
				t.Fatalf("request-id = %q", got)
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("body: %v (%s)", err, rec.Body.String())
			}
			if tc.name == "messages" {
				if body["type"] != "error" {
					t.Fatalf("missing anthropic envelope: %v", body)
				}
				inner, _ := body["error"].(map[string]any)
				if inner["type"] != "api_error" {
					t.Fatalf("anthropic error type = %v", inner)
				}
				return
			}
			inner, _ := body["error"].(map[string]any)
			if inner == nil || inner["message"] == nil || inner["type"] == nil || inner["code"] == nil {
				t.Fatalf("missing openai envelope: %v", body)
			}
		})
	}
}

func TestProtocolErrorUsesRequestStatusMapping(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   string
	}{
		{http.StatusUnauthorized, "authentication_error"},
		{http.StatusForbidden, "permission_error"},
		{http.StatusTooManyRequests, "rate_limit_error"},
		{http.StatusBadRequest, "invalid_request_error"},
		{http.StatusServiceUnavailable, "api_error"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, endpoint.MessagesPath, nil)
		writeProtocolErr(rec, req, tc.status, "x", "y")
		var body struct {
			Error struct {
				Type string `json:"type"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Error.Type != tc.want {
			t.Fatalf("status %d -> %s, want %s", tc.status, body.Error.Type, tc.want)
		}
	}
}
