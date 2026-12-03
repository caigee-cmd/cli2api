package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"
)

func TestReadConversationBodyRequiresOneJSONValue(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		limit   int64
		wantErr error
	}{
		{name: "single object", body: `{"model":"m","messages":[]}`},
		{name: "trailing whitespace", body: `{"model":"m","messages":[]}` + "\n\t "},
		{name: "trailing object", body: `{"model":"m"}{"model":"other"}`, wantErr: ErrMultipleJSONValues},
		{name: "trailing object split", body: `{"model":"m"}` + "\n" + `{"extra":true}`, wantErr: ErrMultipleJSONValues},
		{name: "truncated", body: `{"model":`, wantErr: io.ErrUnexpectedEOF},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			limit := tc.limit
			if limit == 0 {
				limit = int64(len(tc.body) + 1)
			}
			got, err := readConversationBody(bytes.NewReader([]byte(tc.body)), limit)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(got, &decoded); err != nil {
				t.Fatalf("returned body is not the first object: %v", err)
			}
		})
	}
}

func TestReadConversationBodyRejectsOverLimit(t *testing.T) {
	body := `{"model":"m","messages":[{"role":"user","content":"` + string(bytes.Repeat([]byte("a"), 64)) + `"}]}`
	_, err := readConversationBody(bytes.NewReader([]byte(body)), 32)
	var maxErr *http.MaxBytesError
	if !errors.As(err, &maxErr) {
		t.Fatalf("err = %v (%T), want MaxBytesError", err, err)
	}
}

func TestAnthropicPrepareErrorTypes(t *testing.T) {
	if got := anthropicErrorTypeForStatus(http.StatusForbidden); got != "permission_error" {
		t.Fatalf("403 type = %s", got)
	}
	if got := anthropicErrorTypeForStatus(http.StatusServiceUnavailable); got != "api_error" {
		t.Fatalf("503 type = %s", got)
	}
	if got := anthropicErrorTypeForStatus(http.StatusTooManyRequests); got != "rate_limit_error" {
		t.Fatalf("429 type = %s", got)
	}
}
