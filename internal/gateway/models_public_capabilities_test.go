package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHandleModelsPublishesMaximumDeclaredCapabilities(t *testing.T) {
	h := &Handler{
		Models: func(bool, string) ([]map[string]any, error) {
			return []map[string]any{{
				"id":                         "deepseek-v4.1-flash",
				"object":                     "model",
				"provider":                   "workbuddy",
				"catalog_context_length":     300000,
				"catalog_context_length_max": 1000000,
				"context_length":             300000,
				"default_context_length":     300000,
				"prompt_max_tokens_max":      936000,
				"max_output_tokens_max":      128000,
				"supports_max_mode":          true,
			}}, nil
		},
	}
	rec := httptest.NewRecorder()
	h.HandleModels(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data) != 1 {
		t.Fatalf("data=%v", body.Data)
	}
	entry := body.Data[0]
	if entry["context_window"] != float64(1000000) || entry["context_length"] != float64(1000000) {
		t.Fatalf("maximum context=%v", entry["context_length"])
	}
	if entry["max_input_tokens"] != float64(936000) {
		t.Fatalf("maximum input=%v", entry["max_input_tokens"])
	}
	if entry["max_output_tokens"] != float64(128000) {
		t.Fatalf("maximum output=%v", entry["max_output_tokens"])
	}
	for _, key := range []string{
		"catalog_context_length_max", "prompt_max_tokens_max", "max_output_tokens_max", "supports_max_mode",
	} {
		if _, ok := entry[key]; ok {
			t.Fatalf("internal tier field %q leaked: %v", key, entry)
		}
	}
}
