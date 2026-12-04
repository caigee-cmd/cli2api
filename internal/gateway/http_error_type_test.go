package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

func TestOpenAIErrorTypeMapping(t *testing.T) {
	cases := []struct {
		name     string
		kind     string
		status   int
		typ      string
		wantType string
	}{
		{"quota maps to insufficient_quota", accounts.KindQuota, http.StatusTooManyRequests, "", "insufficient_quota"},
		{"auth 401 maps to authentication_error", accounts.KindAuth, http.StatusUnauthorized, "", "authentication_error"},
		{"auth 403 maps to permission_error", accounts.KindAuth, http.StatusForbidden, "", "permission_error"},
		{"rate limit maps to rate_limit_error", accounts.KindRateLimit, http.StatusTooManyRequests, "", "rate_limit_error"},
		{"invalid request maps to invalid_request_error", accounts.KindInvalidRequest, http.StatusBadRequest, "", "invalid_request_error"},
		{"model not available maps to model_not_found", accounts.KindModelNotAvailable, http.StatusBadRequest, "", "model_not_found"},
		{"unavailable 502 maps to api_error", accounts.KindUnavailable, http.StatusBadGateway, "", "api_error"},
		{"recognized upstream type is ignored when kind is specific", accounts.KindQuota, http.StatusTooManyRequests, "rate_limit_error", "insufficient_quota"},
		{"generic api_error must not win", accounts.KindRateLimit, http.StatusTooManyRequests, "api_error", "rate_limit_error"},
		{"generic api_error on auth falls back to kind", accounts.KindAuth, http.StatusUnauthorized, "api_error", "authentication_error"},
		{"specific upstream type used for unknown kind", accounts.KindUnavailable, http.StatusBadGateway, "permission_error", "permission_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			classified := executor.Classified{Kind: tc.kind, Status: tc.status, Type: tc.typ}
			if got := openaiErrorType(classified); got != tc.wantType {
				t.Fatalf("openaiErrorType(%+v) = %q, want %q", classified, got, tc.wantType)
			}
		})
	}
}

func TestOpenAIErrorTypeForStatus(t *testing.T) {
	cases := map[int]string{
		http.StatusUnauthorized:          "authentication_error",
		http.StatusForbidden:             "permission_error",
		http.StatusNotFound:              "invalid_request_error",
		http.StatusTooManyRequests:       "rate_limit_error",
		http.StatusBadRequest:            "invalid_request_error",
		http.StatusUnprocessableEntity:   "invalid_request_error",
		http.StatusRequestEntityTooLarge: "invalid_request_error",
		http.StatusBadGateway:            "api_error",
		http.StatusInternalServerError:   "api_error",
	}
	for status, want := range cases {
		if got := openaiErrorTypeForStatus(status); got != want {
			t.Fatalf("openaiErrorTypeForStatus(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestWriteClassifiedErrEnvelopeCarriesTypeAndRetryAfter(t *testing.T) {
	classified := executor.Classified{
		Kind:       accounts.KindQuota,
		Status:     http.StatusTooManyRequests,
		Code:       "insufficient_quota",
		Message:    "upstream diagnostic that must not reach the client",
		RetryAfter: 45 * time.Second,
	}
	err := executor.NewExecutionError(classified, nil)

	w := httptest.NewRecorder()
	WriteClassifiedErr(w, err)

	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusTooManyRequests)
	}
	if got := w.Header().Get("Retry-After"); got != "45" {
		t.Fatalf("Retry-After = %q, want 45", got)
	}

	var body struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if body.Error.Type != "insufficient_quota" {
		t.Fatalf("error.type = %q, want insufficient_quota", body.Error.Type)
	}
	if body.Error.Code != "insufficient_quota" {
		t.Fatalf("error.code = %q, want insufficient_quota", body.Error.Code)
	}
}

func TestWriteClassifiedErrUsesRealClassifierOutput(t *testing.T) {
	// These cases go through executor.Classify, not a hand-built Classified, so
	// the default Type: "api_error" the classifier stamps on generic failures is
	// part of the input. That default must not beat the Kind/Status mapping.
	cases := []struct {
		name       string
		upstream   int
		body       string
		wantType   string
		wantStatus int
	}{
		{"429 rate limit", http.StatusTooManyRequests, `{"error":{"message":"too many requests","code":"rate_limit_exceeded"}}`, "rate_limit_error", http.StatusTooManyRequests},
		{"401 auth", http.StatusUnauthorized, `{"error":{"message":"unauthorized"}}`, "authentication_error", http.StatusUnauthorized},
		{"403 auth", http.StatusForbidden, `{"error":{"message":"forbidden"}}`, "permission_error", http.StatusForbidden},
		{"429 quota", http.StatusTooManyRequests, `{"error":{"message":"insufficient_quota","code":"insufficient_quota"}}`, "insufficient_quota", http.StatusTooManyRequests},
		{"model not available", http.StatusNotFound, `{"error":{"message":"model_not_available","code":"model_not_available"}}`, "model_not_found", http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			classified := executor.Classify(tc.upstream, tc.body, "", "", "")
			err := executor.NewExecutionError(classified, nil)

			w := httptest.NewRecorder()
			WriteClassifiedErr(w, err)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (classified=%+v)", w.Code, tc.wantStatus, classified)
			}
			var body struct {
				Error struct {
					Type string `json:"type"`
				} `json:"error"`
			}
			if jerr := json.Unmarshal(w.Body.Bytes(), &body); jerr != nil {
				t.Fatalf("decode envelope: %v", jerr)
			}
			if body.Error.Type != tc.wantType {
				t.Fatalf("error.type = %q, want %q (classified.Type=%q kind=%q)", body.Error.Type, tc.wantType, classified.Type, classified.Kind)
			}
		})
	}
}

func TestStructuredStreamErrorCarriesMappedType(t *testing.T) {
	cases := []struct {
		name     string
		kind     string
		status   int
		wantType string
	}{
		{name: "quota", kind: accounts.KindQuota, status: http.StatusTooManyRequests, wantType: "insufficient_quota"},
		{name: "rate limit", kind: accounts.KindRateLimit, status: http.StatusTooManyRequests, wantType: "rate_limit_error"},
		{name: "auth", kind: accounts.KindAuth, status: http.StatusUnauthorized, wantType: "authentication_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			classified := executor.Classified{
				Kind:   tc.kind,
				Status: tc.status,
				Code:   "test_code",
			}
			err := executor.NewExecutionError(classified, nil)
			var buf bytes.Buffer
			if werr := writeStructuredStreamError(&buf, err); werr != nil {
				t.Fatalf("writeStructuredStreamError: %v", werr)
			}
			var dataLine string
			for _, line := range strings.Split(buf.String(), "\n") {
				if strings.HasPrefix(line, "data:") {
					dataLine = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				}
			}
			var envelope struct {
				Error struct {
					Type string `json:"type"`
					Code string `json:"code"`
					Kind string `json:"kind"`
				} `json:"error"`
			}
			if jerr := json.Unmarshal([]byte(dataLine), &envelope); jerr != nil {
				t.Fatalf("decode stream error payload: %v", jerr)
			}
			if envelope.Error.Type != tc.wantType {
				t.Fatalf("error.type = %q, want %q", envelope.Error.Type, tc.wantType)
			}
			if envelope.Error.Kind != tc.kind {
				t.Fatalf("error.kind = %q, want %q", envelope.Error.Kind, tc.kind)
			}
		})
	}
}
