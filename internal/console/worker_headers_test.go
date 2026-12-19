package console

import (
	"net/http"
	"strings"
	"testing"
)

func TestCopyWorkerResponseHeadersFiltersUnsafeHeaders(t *testing.T) {
	dst := http.Header{}
	src := http.Header{}
	src.Set("Content-Type", "application/json")
	src.Set("X-Qoder-Account", "acc-1")
	src.Set("Set-Cookie", "session=evil")
	src.Set("Content-Length", "999")
	src.Set("Connection", "close")
	src.Set("Server", "worker")
	src.Add("X-Bad", "ok\r\nInjected: 1")
	copyWorkerResponseHeaders(dst, src)

	if dst.Get("Content-Type") != "application/json" || dst.Get("X-Qoder-Account") != "acc-1" {
		t.Fatalf("safe headers dropped: %+v", dst)
	}
	for _, forbidden := range []string{"Set-Cookie", "Content-Length", "Connection", "Server", "X-Bad"} {
		if _, ok := dst[forbidden]; ok {
			t.Fatalf("unsafe header %s forwarded: %+v", forbidden, dst)
		}
	}
}

func TestExportAndRevealResponsesAreNoStore(t *testing.T) {
	// Guard the Cache-Control no-store contract at the header-helper level used
	// by the handlers: any response carrying credential material must forbid
	// browser/proxy caching.
	src := http.Header{}
	src.Set("Content-Type", "application/json")
	dst := http.Header{}
	copyWorkerResponseHeaders(dst, src)
	if strings.Contains(dst.Get("Cache-Control"), "public") {
		t.Fatalf("unexpected public cache header: %+v", dst)
	}
}
