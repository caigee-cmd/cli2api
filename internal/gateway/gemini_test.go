package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/endpoint"
)

func TestGeminiPathConstantsParsingAndConstruction(t *testing.T) {
	if endpoint.EmbeddingsPath != "/v1/embeddings" || endpoint.GeminiModelsPath != "/v1beta/models" {
		t.Fatalf("endpoint constants = %q/%q", endpoint.EmbeddingsPath, endpoint.GeminiModelsPath)
	}
	if endpoint.GeminiGenerateContentPath != "/v1beta/models/{model}:generateContent" {
		t.Fatalf("GeminiGenerateContentPath = %q", endpoint.GeminiGenerateContentPath)
	}
	tests := []struct {
		path   string
		model  string
		stream bool
		ok     bool
	}{
		{"/v1beta/models/gemini-2.5-pro:generateContent", "gemini-2.5-pro", false, true},
		{"/v1beta/models/gemini-2.5-pro:streamGenerateContent", "gemini-2.5-pro", true, true},
		{"/v1beta/models/publishers/google/models/gemini-2.5-pro:generateContent", "publishers/google/models/gemini-2.5-pro", false, true},
		{"/v1beta/models/gemini%2F2.5-pro:generateContent", "gemini/2.5-pro", false, true},
		{"/v1beta/models/gemini-2.5-pro:countTokens", "", false, false},
		{"/v1beta/models/:generateContent", "", false, false},
		{"/v1beta/models/../x:generateContent", "", false, false},
		{"/v1beta/models/a/../x:generateContent", "", false, false},
		{"/v1beta/models/gemini-2.5-pro:generateContent/", "", false, false},
		{"/v1beta/models/gemini 2.5:generateContent", "", false, false},
		{"/v1/chat/completions", "", false, false},
	}
	for _, tc := range tests {
		model, stream, ok := endpoint.ParseGeminiGenerateContentPath(tc.path)
		if ok != tc.ok || model != tc.model || stream != tc.stream {
			t.Errorf("ParseGeminiGenerateContentPath(%q) = (%q,%v,%v), want (%q,%v,%v)", tc.path, model, stream, ok, tc.model, tc.stream, tc.ok)
		}
		if ok != endpoint.IsGeminiGenerateContentPath(tc.path) {
			t.Errorf("IsGeminiGenerateContentPath(%q) disagrees", tc.path)
		}
	}
	route := endpoint.GeminiGenerateContentRoute("publishers/google/models/gemini-2.5-pro", true)
	if route != "/v1beta/models/publishers/google/models/gemini-2.5-pro:streamGenerateContent" {
		t.Fatalf("route=%q", route)
	}
	model, stream, ok := endpoint.ParseGeminiGenerateContentPath(route)
	if !ok || model != "publishers/google/models/gemini-2.5-pro" || !stream {
		t.Fatalf("route roundtrip=(%q,%v,%v)", model, stream, ok)
	}
	if !endpoint.IsGeminiModelsPath("/v1beta/models") || !endpoint.IsGeminiPath("/v1beta/models/x:countTokens") {
		t.Fatal("Gemini namespace helpers rejected valid namespace paths")
	}
}

func TestParseGeminiGenerateContentRequestValid(t *testing.T) {
	body := `{
		"contents":[{"role":"user","parts":[{"text":"hello"},{"inlineData":{"mimeType":"image/png","data":"aGVsbG8="}}]}],
		"systemInstruction":{"parts":[{"text":"be concise"}]},
		"generationConfig":{"temperature":0.2,"responseModalities":["TEXT"]},
		"tools":[{"functionDeclarations":[]}]
	}`
	req, err := ParseGeminiGenerateContentRequest([]byte(body), "gemini-2.5-pro", false)
	if err != nil {
		t.Fatalf("ParseGeminiGenerateContentRequest: %v", err)
	}
	if req.Model != "gemini-2.5-pro" || req.Stream || len(req.Contents) != 1 || len(req.Contents[0].Parts) != 2 {
		t.Fatalf("request = %+v", req)
	}
	if req.Contents[0].Parts[0].Text != "hello" || req.Contents[0].Parts[1].InlineData == nil ||
		req.Contents[0].Parts[1].InlineData.MimeType != "image/png" {
		t.Fatalf("parts = %+v", req.Contents[0].Parts)
	}
	if req.SystemInstruction == nil || req.SystemInstruction.Parts[0].Text != "be concise" {
		t.Fatalf("systemInstruction = %+v", req.SystemInstruction)
	}
	if len(req.RawBody) == 0 {
		t.Fatal("RawBody was not retained")
	}

	// Snake_case media fields are accepted too.
	snake := `{"contents":[{"role":"user","parts":[{"inline_data":{"mime_type":"image/jpeg","data":"eA=="}}]}]}`
	if _, err := ParseGeminiGenerateContentRequest([]byte(snake), "gemini-2.5-pro", true); err != nil {
		t.Fatalf("snake_case request: %v", err)
	}
}

func TestParseGeminiGenerateContentRequestRejectsInvalidBodies(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{"empty", ``, "JSON object"},
		{"array", `[]`, "JSON object"},
		{"missing contents", `{}`, "contents required"},
		{"null contents", `{"contents":null}`, "contents required"},
		{"empty contents", `{"contents":[]}`, "must not be empty"},
		{"missing parts", `{"contents":[{"role":"user"}]}`, "parts required"},
		{"empty parts", `{"contents":[{"role":"user","parts":[]}]}`, "must not be empty"},
		{"bad role", `{"contents":[{"role":"employee","parts":[{"text":"hi"}]}]}`, "role must be"},
		{"unknown part", `{"contents":[{"role":"user","parts":[{"foo":"bar"}]}]}`, "must contain text"},
		{"bad text", `{"contents":[{"role":"user","parts":[{"text":1}]}]}`, "text must be a string"},
		{"empty text", `{"contents":[{"role":"user","parts":[{"text":""}]}]}`, "text must not be empty"},
		{"inline missing mime", `{"contents":[{"role":"user","parts":[{"inlineData":{"data":"x"}}]}]}`, "mimeType required"},
		{"inline missing data", `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png"}}]}]}`, "data required"},
		{"bad generation config", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":[]}`, "must be an object"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseGeminiGenerateContentRequest([]byte(tc.body), "gemini-2.5-pro", false)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestGeminiAudioAndVideoCapabilitiesAreRejected(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		capability string
	}{
		{
			name:       "audio inline data",
			body:       `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"audio/wav","data":"AA=="}}]}]}`,
			capability: CapabilityAudio,
		},
		{
			name:       "video file data snake case",
			body:       `{"contents":[{"role":"user","parts":[{"file_data":{"mime_type":"video/mp4","file_uri":"gs://bucket/a.mp4"}}]}]}`,
			capability: CapabilityVideo,
		},
		{
			name:       "audio response modality",
			body:       `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"responseModalities":["TEXT","AUDIO"]}}`,
			capability: CapabilityAudio,
		},
		{
			name:       "video response modality",
			body:       `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generation_config":{"response_modalities":["VIDEO"]}}`,
			capability: CapabilityVideo,
		},
		{
			name:       "audio config",
			body:       `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"audioConfig":{}}`,
			capability: CapabilityAudio,
		},
		{
			name:       "audio in system instruction",
			body:       `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"systemInstruction":{"parts":[{"inlineData":{"mimeType":"audio/ogg","data":"AA=="}}]}}`,
			capability: CapabilityAudio,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseGeminiGenerateContentRequest([]byte(tc.body), "gemini-2.5-pro", false)
			if err == nil || !IsCapabilityUnsupported(err) {
				t.Fatalf("err=%v, want capability unsupported", err)
			}
			if !strings.Contains(err.Error(), tc.capability) {
				t.Fatalf("err=%q does not name capability %q", err.Error(), tc.capability)
			}
			rec := httptest.NewRecorder()
			WriteGeminiHTTPError(rec, err)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"reason":"unsupported_capability"`) {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestGatewayCapabilityMatrixAndErrors(t *testing.T) {
	if CapabilitySupported(CapabilityAudio) || CapabilitySupported(CapabilityVideo) {
		t.Fatal("audio/video must be marked unsupported")
	}
	if !CapabilitySupported(CapabilityEmbeddings) || !CapabilitySupported(CapabilityGeminiGenerateContent) {
		t.Fatal("implemented capabilities must be marked supported")
	}
	if CapabilitySupported("unknown-capability") {
		t.Fatal("unknown capability must fail closed")
	}
	var audio, video *CapabilityMatrixEntry
	for _, entry := range CapabilityMatrix() {
		switch entry.Capability {
		case CapabilityAudio:
			copyEntry := entry
			audio = &copyEntry
		case CapabilityVideo:
			copyEntry := entry
			video = &copyEntry
		}
	}
	if audio == nil || video == nil || audio.Status != http.StatusNotImplemented || audio.Code != CapabilityUnsupportedCode {
		t.Fatalf("matrix audio=%+v video=%+v", audio, video)
	}

	rec := httptest.NewRecorder()
	WriteCapabilityUnsupported(rec, CapabilityVideo)
	if rec.Code != http.StatusNotImplemented || !strings.Contains(rec.Body.String(), `"code":"unsupported_capability"`) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	WriteGeminiUnsupportedCapability(rec, CapabilityAudio)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"unsupported_capability"`) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestGeminiResponseAndPathAwareReader(t *testing.T) {
	response := NewGeminiGenerateContentResponse("gemini-2.5-pro", "hello", 3, 2)
	rec := httptest.NewRecorder()
	WriteGeminiGenerateContentResponse(rec, response)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	candidates, _ := payload["candidates"].([]any)
	if len(candidates) != 1 || payload["modelVersion"] != "gemini-2.5-pro" {
		t.Fatalf("payload=%s", rec.Body.String())
	}
	usage, _ := payload["usageMetadata"].(map[string]any)
	if usage["totalTokenCount"] != float64(5) {
		t.Fatalf("usage=%v", usage)
	}

	h := &Handler{}
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent", bytes.NewReader(body))
	parsed, raw, ok := h.DecodeGeminiGenerateContentRequestFromPath(httptest.NewRecorder(), req)
	if !ok || !parsed.Stream || parsed.Model != "gemini-2.5-pro" || string(raw) != string(body) {
		t.Fatalf("path-aware parse ok=%v req=%+v raw=%s", ok, parsed, raw)
	}
	rec = httptest.NewRecorder()
	badReq := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:countTokens", bytes.NewReader(body))
	if _, _, ok := h.DecodeGeminiGenerateContentRequestFromPath(rec, badReq); ok || rec.Code != http.StatusNotFound {
		t.Fatalf("unsupported action ok=%v status=%d body=%s", ok, rec.Code, rec.Body.String())
	}
}
