package auth

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// startLoopback starts a loopback listener and returns its base URL plus a
// channel that receives the callback URL the provider handler saw.
func startLoopback(t *testing.T, title string) (string, <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	got := make(chan string, 4)
	ServeLoopback(ln, "/callback", title, func(_ context.Context, rawURL string) error {
		got <- rawURL
		return nil
	})
	return "http://" + ln.Addr().String() + "/callback", got
}

func waitCallback(t *testing.T, got <-chan string) string {
	t.Helper()
	select {
	case value := <-got:
		return value
	case <-time.After(2 * time.Second):
		t.Fatal("callback handler was not called")
		return ""
	}
}

func TestLoopbackCallbackQueryString(t *testing.T) {
	base, got := startLoopback(t, "Query")
	resp, err := http.Get(base + "?code=secret&siteId=1&tempToken=tt")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	u, err := url.Parse(waitCallback(t, got))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("code") != "secret" || q.Get("siteId") != "1" || q.Get("tempToken") != "tt" {
		t.Fatalf("query callback = %q", u.String())
	}
}

// DevEco's authorization page submits its callback as a POST form body, not a
// query string. The loopback handler must fold those fields into the URL the
// provider callback parses.
func TestLoopbackCallbackPostFormBody(t *testing.T) {
	base, got := startLoopback(t, "Form")
	form := url.Values{
		"code":      {"secret"},
		"siteId":    {"1"},
		"tempToken": {"tt&extra=1"},
	}
	resp, err := http.Post(base, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	u, err := url.Parse(waitCallback(t, got))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("code") != "secret" || q.Get("siteId") != "1" || q.Get("tempToken") != "tt&extra=1" {
		t.Fatalf("form callback = %q", u.String())
	}
}

func TestLoopbackCallbackPostFormWithQueryKeepsBoth(t *testing.T) {
	base, got := startLoopback(t, "Both")
	form := url.Values{"tempToken": {"from-body"}}
	resp, err := http.Post(base+"?code=secret&siteId=1", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	u, err := url.Parse(waitCallback(t, got))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("code") != "secret" || q.Get("siteId") != "1" || q.Get("tempToken") != "from-body" {
		t.Fatalf("merged callback = %q", u.String())
	}
}
