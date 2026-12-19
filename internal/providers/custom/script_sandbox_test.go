package custom

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The goja runtime must stay a pure expression evaluator: no host bridge may
// expose filesystem, process, timers or ambient network access to a saved
// usage script.
func TestUsageScriptHasNoHostBindings(t *testing.T) {
	source := `({
  request: { url: "https://api.example.com/balance", method: "GET", headers: {} },
  extractor: function(response) {
    var names = ["require", "process", "Deno", "Bun", "fetch", "XMLHttpRequest",
                 "setTimeout", "setInterval", "setImmediate", "WebSocket", "importScripts"];
    for (var i = 0; i < names.length; i++) {
      if (typeof globalThis[names[i]] !== "undefined") {
        throw new Error("host binding exposed: " + names[i]);
      }
    }
    return { isValid: true, remaining: 7, total: 10, used: 3, unit: "credits" };
  }
})`
	program, err := compileUsageProgram(source)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	got, err := program.extract([]byte(`{}`), nil, 500000)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if got.remaining != 7 || got.total != 10 || got.used != 3 {
		t.Fatalf("extraction = %+v", got)
	}
}

func TestUsageScriptExtractorTimesOut(t *testing.T) {
	prev := usageScriptTimeout
	usageScriptTimeout = 40 * time.Millisecond
	defer func() { usageScriptTimeout = prev }()

	program, err := compileUsageProgram(`({
  request: { url: "https://api.example.com/balance", method: "GET", headers: {} },
  extractor: function() { while (true) {} }
})`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	start := time.Now()
	if _, err := program.extract([]byte(`{}`), nil, 1); err == nil {
		t.Fatal("infinite loop extractor must be interrupted")
	} else if !strings.Contains(strings.ToLower(err.Error()), "timed out") {
		t.Fatalf("error = %v, want timeout interrupt", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("interrupt took %s", elapsed)
	}
}

func TestUsageScriptStackIsBounded(t *testing.T) {
	program, err := compileUsageProgram(`({
  request: { url: "https://api.example.com/balance", method: "GET", headers: {} },
  extractor: function() { function recurse() { return recurse(); } return recurse(); }
})`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if _, err := program.extract([]byte(`{}`), nil, 1); err == nil {
		t.Fatal("unbounded recursion must fail instead of exhausting the Go stack")
	}
}

func TestUsageSendRejectsOversizedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		chunk := strings.Repeat("a", 64<<10)
		for written := 0; written <= maxUsageResponseBytes; written += len(chunk) {
			if _, err := w.Write([]byte(chunk)); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	_, err := usageSend(context.Background(), server.Client(), usageRequest{URL: server.URL, Method: http.MethodGet})
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("error = %v, want response size rejection", err)
	}
}

func TestValidateUsageURLRejectsMetadataStyleCleartext(t *testing.T) {
	for _, raw := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.5/usage",
		"http://internal.example.com/usage",
	} {
		if err := validateUsageURL(raw); err == nil {
			t.Errorf("validateUsageURL(%q) must reject cleartext remote URLs", raw)
		}
	}
}

func TestValidateUsageURLRejectsMetadataHTTPS(t *testing.T) {
	t.Setenv(usageFetchAllowPrivateEnv, "")
	for _, raw := range []string{
		"https://169.254.169.254/latest/meta-data/",
		"https://10.0.0.5/usage",
		"https://192.168.1.1/billing",
		"https://100.64.0.1/usage",
	} {
		if err := validateUsageURL(raw); err == nil {
			t.Errorf("validateUsageURL(%q) must reject private/metadata HTTPS", raw)
		}
	}
	if err := validateUsageURL("https://127.0.0.1:8443/usage"); err != nil {
		t.Fatalf("loopback HTTPS must stay allowed: %v", err)
	}
}

func TestValidateUsageURLAllowsPrivateHTTPSWhenOptedIn(t *testing.T) {
	t.Setenv(usageFetchAllowPrivateEnv, "1")
	if err := validateUsageURL("https://10.0.0.5/usage"); err != nil {
		t.Fatalf("opt-in must allow private HTTPS: %v", err)
	}
}

func TestUsageSendRejectsPrivateHTTPSRedirect(t *testing.T) {
	t.Setenv(usageFetchAllowPrivateEnv, "")
	private := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer private.Close()
	public := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer public.Close()

	_, err := usageSend(context.Background(), public.Client(), usageRequest{URL: public.URL, Method: http.MethodGet})
	if err == nil {
		t.Fatal("redirect to metadata must be rejected")
	}
	if !strings.Contains(err.Error(), "redirect") && !strings.Contains(err.Error(), "public") && !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("error = %v, want redirect/private rejection", err)
	}
}
