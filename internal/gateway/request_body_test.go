package gateway

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestRequestBodyReadTimeoutUsesProtocolError(t *testing.T) {
	h := &Handler{}
	for _, test := range []struct {
		path, encoding, marker string
		handle                 http.HandlerFunc
	}{
		{"/v1/chat/completions", "", "request_timeout", h.HandleChatCompletions},
		{"/v1/chat/completions", "gzip", "request_timeout", h.HandleChatCompletions},
		{"/v1/messages", "", "api_error", h.HandleAnthropicMessages},
		{"/v1/responses", "", "request_timeout", h.HandleResponses},
		{"/v1/embeddings", "", "request_timeout", func(w http.ResponseWriter, r *http.Request) {
			h.ReadEmbeddingsRequest(w, r)
		}},
		{"/v1beta/models/mock:generateContent", "", "request_timeout", func(w http.ResponseWriter, r *http.Request) {
			h.ReadGeminiGenerateContentRequest(w, r, "mock", false)
		}},
	} {
		t.Run(test.path+" "+test.encoding, func(t *testing.T) {
			err := &net.OpError{
				Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded,
				Addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 3010},
			}
			req := httptest.NewRequest(http.MethodPost, test.path, iotest.ErrReader(err))
			req.Header.Set("Content-Encoding", test.encoding)
			w := httptest.NewRecorder()
			test.handle.ServeHTTP(w, req)
			var body struct {
				Error struct {
					Code, Type, Message string
				}
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			marker := body.Error.Code
			if test.path == "/v1/messages" {
				marker = body.Error.Type
			}
			if w.Code != http.StatusRequestTimeout || marker != test.marker || body.Error.Message != "timed out reading request body" {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body)
			}
		})
	}
}

func gzipBody(t *testing.T, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(payload); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

// A gzip-compressed chat request must decode and route exactly like the plain
// one. This is the whole point of the feature: the same JSON, fewer bytes on the
// wire.
func TestChatCompletionsAcceptsGzipBody(t *testing.T) {
	plain := []byte(`{"model":"qoder/mock","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
	compressed := gzipBody(t, plain)

	var gotBody []byte
	h, closeAll := newBodyTestHandler(t, func(w http.ResponseWriter, r *http.Request) {
		decoded, _ := io.ReadAll(r.Body)
		gotBody = decoded
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "mock",
			"choices": []any{map[string]any{"message": map[string]any{"content": "ok"}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1},
		})
	})
	defer closeAll()

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(compressed))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	// The upstream must see the inflated JSON: the encoding is a transport
	// detail between caller and gateway, never forwarded.
	if !bytes.Contains(gotBody, []byte(`"hi"`)) {
		t.Fatalf("upstream body did not contain the message: %s", gotBody)
	}
}

// The default path is untouched: no header means no decoding, byte for byte.
func TestChatCompletionsUncompressedBodyUnchanged(t *testing.T) {
	h, closeAll := newBodyTestHandler(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "mock",
			"choices": []any{map[string]any{"message": map[string]any{"content": "ok"}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1},
		})
	})
	defer closeAll()

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"qoder/mock","stream":false,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

// An encoding the gateway cannot decode must name itself instead of surfacing as
// a JSON syntax error.
func TestChatCompletionsRejectsUnknownEncoding(t *testing.T) {
	h, closeAll := newBodyTestHandler(t, func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("upstream must not be called")
	})
	defer closeAll()

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"qoder/mock","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Encoding", "zstd")
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status = %d, want 415; body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "zstd") {
		t.Fatalf("error does not name the encoding: %s", recorder.Body.String())
	}
}

// Corrupt gzip must be a clear 400, not a panic or a silent empty body.
func TestChatCompletionsRejectsCorruptGzip(t *testing.T) {
	h, closeAll := newBodyTestHandler(t, func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("upstream must not be called")
	})
	defer closeAll()

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader("this is definitely not gzip"))
	req.Header.Set("Content-Encoding", "gzip")
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", recorder.Code, recorder.Body.String())
	}
}

// The inflated size is bounded independently of the compressed size, so a small
// gzip body cannot expand into an unbounded read. Crossing the limit must
// error rather than silently truncate: a prefix that happens to be valid JSON
// must not be accepted as the full body.
func TestDecodeRequestBodyBoundsInflatedSize(t *testing.T) {
	// 8 MiB of zeros compresses to a few KB; ask for a 4 KiB inflated limit.
	big := bytes.Repeat([]byte("a"), 8<<20)
	compressed := gzipBody(t, big)

	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(compressed))
	req.Header.Set("Content-Encoding", "gzip")
	recorder := httptest.NewRecorder()

	body := decodeRequestBody(recorder, req, int64(len(compressed)), 4096)
	defer body.Close()
	if body.err != nil {
		t.Fatalf("decodeRequestBody: %v", body.err)
	}
	got, err := io.ReadAll(body)
	if !errors.Is(err, ErrInflatedBodyTooLarge) {
		t.Fatalf("read error = %v, want ErrInflatedBodyTooLarge", err)
	}
	if len(got) > 4096 {
		t.Fatalf("inflated read = %d bytes, want <= 4096", len(got))
	}
}

// A JSON object that is still incomplete at the inflated cap must surface as
// "body too large", not as a syntax error from a silent EOF at the cut.
func TestDecodeRequestBodyRejectsIncompleteJSONAtLimit(t *testing.T) {
	payload := append([]byte(`{"model":"qoder/mock","stream":false,"messages":[{"role":"user","content":"`),
		append(bytes.Repeat([]byte("a"), 64<<10), []byte(`"}]}`)...)...)
	compressed := gzipBody(t, payload)
	limit := int64(1024)

	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(compressed))
	req.Header.Set("Content-Encoding", "gzip")
	recorder := httptest.NewRecorder()

	body := decodeRequestBody(recorder, req, int64(len(compressed)), limit)
	defer body.Close()
	if body.err != nil {
		t.Fatalf("decodeRequestBody: %v", body.err)
	}
	var decoded map[string]any
	err := json.NewDecoder(body).Decode(&decoded)
	if !isRequestBodyTooLarge(err) {
		t.Fatalf("json decode error = %v (%T), want ErrInflatedBodyTooLarge (LimitReader would have surfaced a syntax error)", err, err)
	}
}

// An inflated body that lands exactly on the limit is fine: the cap is not
// exclusive of a body that fits.
func TestDecodeRequestBodyAcceptsExactInflatedLimit(t *testing.T) {
	payload := []byte(`{"ok":true}`)
	compressed := gzipBody(t, payload)

	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(compressed))
	req.Header.Set("Content-Encoding", "gzip")
	recorder := httptest.NewRecorder()

	body := decodeRequestBody(recorder, req, int64(len(compressed)), int64(len(payload)))
	defer body.Close()
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("body = %q, want %q", got, payload)
	}
}

// The cap is measured in decompressed bytes, and a body that fills it exactly
// must still come back whole when the reader is fed one small buffer at a time.
// A peek that consumes the final byte and then discards it would pass the
// one-shot read above and fail here.
func TestDecodeRequestBodyAcceptsExactInflatedLimitInChunks(t *testing.T) {
	payload := append([]byte(`{"k":"`), append(bytes.Repeat([]byte("a"), 800), []byte(`"}`)...)...)
	compressed := gzipBody(t, payload)

	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(compressed))
	req.Header.Set("Content-Encoding", "gzip")
	recorder := httptest.NewRecorder()

	body := decodeRequestBody(recorder, req, int64(len(compressed)), int64(len(payload)))
	defer body.Close()
	got := make([]byte, 0, len(payload))
	buf := make([]byte, 64)
	for {
		n, err := body.Read(buf)
		got = append(got, buf[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read: %v", err)
		}
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("body len = %d, want %d", len(got), len(payload))
	}
}

// identity is the explicit "not compressed" spelling and must behave like no
// header at all.
func TestDecodeRequestBodyIdentityIsTransparent(t *testing.T) {
	payload := []byte(`{"a":1}`)
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(payload))
	req.Header.Set("Content-Encoding", "identity")
	recorder := httptest.NewRecorder()

	body := decodeRequestBody(recorder, req, 1<<20, 1<<20)
	defer body.Close()
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("body = %q, want %q", got, payload)
	}
}

// x-gzip is the legacy alias; some clients still send it.
func TestDecodeRequestBodyAcceptsXGzip(t *testing.T) {
	payload := []byte(`{"b":2}`)
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(gzipBody(t, payload)))
	req.Header.Set("Content-Encoding", "x-gzip")
	recorder := httptest.NewRecorder()

	body := decodeRequestBody(recorder, req, 1<<20, 1<<20)
	defer body.Close()
	if body.err != nil {
		t.Fatalf("decodeRequestBody: %v", body.err)
	}
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("body = %q, want %q", got, payload)
	}
}

// /v1/messages decode failures must keep the Anthropic error envelope, not
// the OpenAI shape writeRequestBodyError would otherwise emit.
func TestAnthropicMessagesDecodeErrorUsesAnthropicShape(t *testing.T) {
	h, closeAll := newBodyTestHandler(t, func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("upstream must not be called")
	})
	defer closeAll()

	for _, tc := range []struct {
		name    string
		body    *bytes.Reader
		enc     string
		status  int
		contain string
	}{
		{
			name:    "unknown encoding",
			body:    bytes.NewReader([]byte(`{"model":"qoder/mock","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)),
			enc:     "zstd",
			status:  http.StatusUnsupportedMediaType,
			contain: "zstd",
		},
		{
			name:    "corrupt gzip",
			body:    bytes.NewReader([]byte("this is definitely not gzip")),
			enc:     "gzip",
			status:  http.StatusBadRequest,
			contain: "gzip",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", tc.body)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Content-Encoding", tc.enc)
			recorder := httptest.NewRecorder()
			h.ServeHTTP(recorder, req)

			if recorder.Code != tc.status {
				t.Fatalf("status = %d, want %d; body = %s", recorder.Code, tc.status, recorder.Body.String())
			}
			var payload map[string]any
			if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
				t.Fatalf("response is not JSON: %v", err)
			}
			if payload["type"] != "error" {
				t.Fatalf("shape = %s, want Anthropic {type:error,...}", recorder.Body.String())
			}
			errObj, _ := payload["error"].(map[string]any)
			if errObj == nil {
				t.Fatalf("missing error object: %s", recorder.Body.String())
			}
			if _, hasCode := errObj["code"]; hasCode {
				t.Fatalf("OpenAI error shape leaked a code field: %s", recorder.Body.String())
			}
			msg, _ := errObj["message"].(string)
			if !strings.Contains(msg, tc.contain) {
				t.Fatalf("message %q does not contain %q", msg, tc.contain)
			}
		})
	}
}

// Anthropic callers get the same treatment; the compat endpoint shares the
// decoding path.
func TestAnthropicMessagesAcceptsGzipBody(t *testing.T) {
	plain := []byte(`{"model":"qoder/mock","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	h, closeAll := newBodyTestHandler(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "mock",
			"choices": []any{map[string]any{"message": map[string]any{"content": "ok"}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1},
		})
	})
	defer closeAll()

	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(gzipBody(t, plain)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

// Native /v1/responses reads the whole body as bytes, so it needs the same
// decoding or a compressed request would fail JSON parsing.
func TestResponsesAcceptsGzipBody(t *testing.T) {
	plain := []byte(`{"model":"qoder/mock","input":"hi"}`)
	h, closeAll := newBodyTestHandler(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "mock",
			"choices": []any{map[string]any{"message": map[string]any{"content": "ok"}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1},
		})
	})
	defer closeAll()

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(gzipBody(t, plain)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

var _ = translate.MaxNativeRequestBytes

// newBodyTestHandler builds a gateway Handler whose executor points at a stub
// upstream, mirroring how the streaming tests wire the real code path.
func newBodyTestHandler(t *testing.T, upstream http.HandlerFunc) (http.Handler, func()) {
	t.Helper()
	upstreamSrv := httptest.NewServer(upstream)
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "acct", URL: upstreamSrv.URL, Provider: "qoder", Region: "global", Runtime: "child_process"})
	exec := executor.NewChatExecutor(pool, "")
	exec.HTTPClient = upstreamSrv.Client()
	handler := &Handler{Executor: exec, Pool: pool}

	var mux http.ServeMux
	mux.HandleFunc("/v1/chat/completions", handler.HandleChatCompletions)
	mux.HandleFunc("/v1/messages", handler.HandleAnthropicMessages)
	mux.HandleFunc("/v1/responses", handler.HandleResponses)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := auth.WithIdentity(r.Context(), auth.Identity{Kind: auth.KindKey, KeyID: "test"})
		mux.ServeHTTP(w, r.WithContext(ctx))
	}), upstreamSrv.Close
}
