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
