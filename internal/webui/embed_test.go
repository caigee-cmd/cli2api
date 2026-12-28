package webui

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func findAsset(t *testing.T, sheet *assetsheet, prefix string, wantGzip bool) string {
	t.Helper()
	for name, file := range sheet.files {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		if wantGzip && file.gzip == nil {
			continue
		}
		return name
	}
	t.Fatalf("no embedded asset under %q (gzip=%v)", prefix, wantGzip)
	return ""
}

func TestAssetHandlerServesHashedAssetsImmutableAndGzipped(t *testing.T) {
	sheet := defaultAssets()
	name := findAsset(t, sheet, "assets/", true)
	file := sheet.files[name]

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/"+name, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != hashedAssetCache {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q", got)
	}
	if got := rec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Fatalf("Vary = %q", got)
	}
	if file.ctype == "" || rec.Header().Get("Content-Type") != file.ctype {
		t.Fatalf("Content-Type = %q want %q", rec.Header().Get("Content-Type"), file.ctype)
	}
	reader, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	plain, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	if !bytes.Equal(plain, file.raw) {
		t.Fatalf("gzip body does not round-trip %s", name)
	}

	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}
	conditional := httptest.NewRecorder()
	again := httptest.NewRequest(http.MethodGet, "/"+name, nil)
	again.Header.Set("If-None-Match", etag)
	Handler().ServeHTTP(conditional, again)
	if conditional.Code != http.StatusNotModified {
		t.Fatalf("conditional status = %d", conditional.Code)
	}
	if conditional.Body.Len() != 0 {
		t.Fatalf("304 carried %d body bytes", conditional.Body.Len())
	}

	head := httptest.NewRecorder()
	headReq := httptest.NewRequest(http.MethodHead, "/"+name, nil)
	headReq.Header.Set("Accept-Encoding", "gzip")
	Handler().ServeHTTP(head, headReq)
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Fatalf("HEAD status=%d body=%d", head.Code, head.Body.Len())
	}
	if head.Header().Get("Content-Length") == "" {
		t.Fatal("HEAD missing Content-Length")
	}
}

func TestAssetHandlerHonorsGzipOptOut(t *testing.T) {
	sheet := defaultAssets()
	name := findAsset(t, sheet, "assets/", true)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/"+name, nil)
	req.Header.Set("Accept-Encoding", "gzip;q=0")
	Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q with gzip opted out", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), sheet.files[name].raw) {
		t.Fatalf("identity body does not match %s", name)
	}
}

func TestAssetHandlerStableFilesAndMisses(t *testing.T) {
	stable := httptest.NewRecorder()
	Handler().ServeHTTP(stable, httptest.NewRequest(http.MethodGet, "/favicon.svg", nil))
	if stable.Code != http.StatusOK {
		t.Fatalf("favicon status = %d", stable.Code)
	}
	if got := stable.Header().Get("Cache-Control"); got != stableAssetCache {
		t.Fatalf("favicon Cache-Control = %q", got)
	}

	miss := httptest.NewRecorder()
	Handler().ServeHTTP(miss, httptest.NewRequest(http.MethodGet, "/assets/missing.js", nil))
	if miss.Code != http.StatusNotFound {
		t.Fatalf("missing asset status = %d", miss.Code)
	}

	traversal := httptest.NewRecorder()
	Handler().ServeHTTP(traversal, httptest.NewRequest(http.MethodGet, "/../../etc/passwd", nil))
	if traversal.Code != http.StatusNotFound {
		t.Fatalf("traversal status = %d", traversal.Code)
	}

	post := httptest.NewRecorder()
	Handler().ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/favicon.svg", nil))
	if post.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d", post.Code)
	}
	if allow := post.Header().Get("Allow"); allow != "GET, HEAD" {
		t.Fatalf("Allow = %q", allow)
	}
}

func TestIndexHTMLReturnsIsolatedCopy(t *testing.T) {
	first, err := IndexHTML()
	if err != nil {
		t.Fatalf("IndexHTML: %v", err)
	}
	if len(first) == 0 {
		t.Fatal("empty index")
	}
	original := first[0]
	first[0] = 'X'
	second, err := IndexHTML()
	if err != nil {
		t.Fatalf("IndexHTML: %v", err)
	}
	if second[0] != original {
		t.Fatal("IndexHTML returned shared bytes; a caller mutated the shell")
	}
}
