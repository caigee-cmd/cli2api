package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The middleware envelopes are the first error a client sees for the two most
// common failures (a missing key and a console-only key), so they must carry
// the same OpenAI error.type vocabulary as the public gateway.
func TestWriteErrCarriesOpenAIErrorType(t *testing.T) {
	cases := []struct {
		status   int
		code     string
		wantType string
	}{
		{http.StatusUnauthorized, "invalid_api_key", "authentication_error"},
		{http.StatusForbidden, "console_key_required", "permission_error"},
		{http.StatusServiceUnavailable, "service_updating", "api_error"},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		writeErr(w, tc.status, tc.code, "message")
		if w.Code != tc.status {
			t.Fatalf("status = %d, want %d", w.Code, tc.status)
		}
		var body struct {
			Error struct {
				Type string `json:"type"`
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode envelope: %v", err)
		}
		if body.Error.Type != tc.wantType {
			t.Fatalf("error.type = %q, want %q (code=%q)", body.Error.Type, tc.wantType, tc.code)
		}
		if body.Error.Code != tc.code {
			t.Fatalf("error.code = %q, want %q", body.Error.Code, tc.code)
		}
	}
}
