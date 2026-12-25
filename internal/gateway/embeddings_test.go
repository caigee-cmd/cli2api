package gateway

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func embeddingsGzipBody(t *testing.T, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	if _, err := writer.Write(payload); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func TestParseEmbeddingsRequestInputShapes(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		kind     EmbeddingsInputKind
		count    int
		texts    []string
		tokenIDs [][]int
	}{
		{
			name:  "single string",
			body:  `{"model":"text-embedding-3-small","input":"hello","encoding_format":"FLOAT","dimensions":128,"user":"u"}`,
			kind:  EmbeddingsInputString,
			count: 1,
			texts: []string{"hello"},
		},
		{
			name:  "string array",
			body:  `{"model":"m","input":["one","two"]}`,
			kind:  EmbeddingsInputStrings,
			count: 2,
			texts: []string{"one", "two"},
		},
		{
			name:     "token IDs",
			body:     `{"model":"m","input":[1,2,3]}`,
			kind:     EmbeddingsInputTokens,
			count:    1,
			tokenIDs: [][]int{{1, 2, 3}},
		},
		{
			name:     "token ID lists",
			body:     `{"model":"m","input":[[1,2],[3,4]]}`,
			kind:     EmbeddingsInputTokenLists,
			count:    2,
			tokenIDs: [][]int{{1, 2}, {3, 4}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, err := ParseEmbeddingsRequest([]byte(tc.body))
			if err != nil {
				t.Fatalf("ParseEmbeddingsRequest: %v", err)
			}
			if req.InputKind != tc.kind || req.InputCount() != tc.count {
				t.Fatalf("kind=%q count=%d, want %q/%d", req.InputKind, req.InputCount(), tc.kind, tc.count)
			}
			if tc.texts != nil && strings.Join(req.Texts, ",") != strings.Join(tc.texts, ",") {
				t.Fatalf("texts=%v, want %v", req.Texts, tc.texts)
			}
			if tc.tokenIDs != nil {
				got, _ := json.Marshal(req.TokenIDs)
				want, _ := json.Marshal(tc.tokenIDs)
				if string(got) != string(want) {
					t.Fatalf("tokenIDs=%s, want %s", got, want)
				}
			}
			if req.Model == "" {
				t.Fatal("model was not normalized")
			}
		})
	}
	req, err := ParseEmbeddingsRequest([]byte(`{"model":" text-embedding-3-small ","input":"hello","encoding_format":"FLOAT","dimensions":128,"user":"u"}`))
	if err != nil {
		t.Fatal(err)
	}
	if req.Model != "text-embedding-3-small" || req.EncodingFormat != "float" || req.EffectiveEncodingFormat() != "float" {
		t.Fatalf("normalized request = %+v", req)
	}
	if req.Dimensions == nil || *req.Dimensions != 128 || req.User != "u" {
		t.Fatalf("optional fields = %+v", req)
	}
}

func TestParseEmbeddingsRequestRejectsInvalidBodies(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{"empty", ``, "JSON object"},
		{"null", `null`, "JSON object"},
		{"array", `[]`, "JSON object"},
		{"bad json", `{"model":"m",`, "unexpected end"},
		{"missing model", `{"input":"hello"}`, "model required"},
		{"missing input", `{"model":"m"}`, "input required"},
		{"null input", `{"model":"m","input":null}`, "input required"},
		{"empty string", `{"model":"m","input":""}`, "must not be empty"},
		{"empty array", `{"model":"m","input":[]}`, "must not be empty"},
		{"mixed array", `{"model":"m","input":["a",1]}`, "only non-empty strings"},
		{"empty nested list", `{"model":"m","input":[[]]}`, "non-empty token ID arrays"},
		{"negative token", `{"model":"m","input":[-1]}`, "non-negative integers"},
		{"fractional token", `{"model":"m","input":[1.5]}`, "non-negative integers"},
		{"zero dimensions", `{"model":"m","input":"x","dimensions":0}`, "positive integer"},
		{"negative dimensions", `{"model":"m","input":"x","dimensions":-1}`, "positive integer"},
		{"bad encoding", `{"model":"m","input":"x","encoding_format":"hex"}`, "float or base64"},
		{"bad user", `{"model":"m","input":"x","user":1}`, "cannot unmarshal"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseEmbeddingsRequest([]byte(tc.body))
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error=%q, want substring %q", err.Error(), tc.want)
			}
		})
	}
}

func TestReadEmbeddingsRequestBodyLimitAndGzip(t *testing.T) {
	valid := []byte(`{"model":"m","input":"hello"}`)
	h := &Handler{MaxRequestBodyBytes: 16}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", bytes.NewReader(valid))
	if _, _, ok := h.ReadEmbeddingsRequest(rec, req); ok {
		t.Fatal("oversized body was accepted")
	}
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status=%d body=%s", rec.Code, rec.Body.String())
	}

	h = &Handler{}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/embeddings", bytes.NewReader(embeddingsGzipBody(t, valid)))
	req.Header.Set("Content-Encoding", "gzip")
	parsed, raw, ok := h.ReadEmbeddingsRequest(rec, req)
	if !ok || parsed.InputKind != EmbeddingsInputString || string(raw) != string(valid) {
		t.Fatalf("gzip parse ok=%v req=%+v raw=%s rec=%d/%s", ok, parsed, raw, rec.Code, rec.Body.String())
	}
}

func TestWriteEmbeddingsResponseAndErrors(t *testing.T) {
	response := NewEmbeddingsResponse("text-embedding-3-small", []EmbeddingData{
		{Embedding: []float64{0.1, 0.2}},
	}, 7)
	rec := httptest.NewRecorder()
	WriteEmbeddingsResponse(rec, response)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["object"] != "list" || payload["model"] != "text-embedding-3-small" {
		t.Fatalf("payload=%s", rec.Body.String())
	}
	data, _ := payload["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("data=%v", payload["data"])
	}
	item, _ := data[0].(map[string]any)
	if item["object"] != "embedding" || item["index"] != float64(0) {
		t.Fatalf("item=%v", item)
	}
	usage, _ := payload["usage"].(map[string]any)
	if usage["prompt_tokens"] != float64(7) || usage["total_tokens"] != float64(7) {
		t.Fatalf("usage=%v", usage)
	}

	rec = httptest.NewRecorder()
	WriteEmbeddingsHTTPError(rec, invalidEmbeddingsRequest("bad input"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"invalid_request"`) {
		t.Fatalf("invalid error status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	WriteEmbeddingsHTTPError(rec, NewCapabilityUnsupportedError(CapabilityAudio, http.StatusBadRequest))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"unsupported_capability"`) {
		t.Fatalf("capability error status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	WriteEmbeddingsHTTPError(rec, providers.ErrUnsupported)
	if rec.Code != http.StatusNotImplemented || !strings.Contains(rec.Body.String(), `"code":"unsupported_capability"`) {
		t.Fatalf("provider unsupported status=%d body=%s", rec.Code, rec.Body.String())
	}
}
