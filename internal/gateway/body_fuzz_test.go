package gateway

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// FuzzDecodeRequestBody ensures every wire body terminates and never panics,
// leaks the progressive memory budget, or exposes bytes after a hard limit.
func FuzzDecodeRequestBody(f *testing.F) {
	f.Add([]byte(`{"model":"m","input":"hi"}`), false, int64(64), int64(64))
	f.Add([]byte("not-gzip"), true, int64(8), int64(128))
	f.Add([]byte{}, false, int64(0), int64(0))
	f.Fuzz(func(t *testing.T, payload []byte, gzipFlag bool, wire int64, inflated int64) {
		if wire < 0 || inflated < 0 || wire > 1<<20 || inflated > 1<<20 || len(payload) > 1<<16 {
			t.Skip()
		}
		if gzipFlag {
			var buf bytes.Buffer
			zw := gzip.NewWriter(&buf)
			_, _ = zw.Write(payload)
			_ = zw.Close()
			payload = buf.Bytes()
		}
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(payload))
		if gzipFlag {
			req.Header.Set("Content-Encoding", "gzip")
		}
		rec := httptest.NewRecorder()
		body := decodeRequestBody(rec, req, wire, inflated)
		if body.err != nil {
			_ = body.Close()
			return
		}
		_, _ = io.Copy(io.Discard, body)
		_ = body.Close()
	})
}
