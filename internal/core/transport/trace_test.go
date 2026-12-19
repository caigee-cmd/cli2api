package transport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/tracectx"
)

type captureTransport struct {
	header string
	calls  int
}

func (c *captureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.calls++
	c.header = req.Header.Get("traceparent")
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
}

func TestTraceRoundTripperInjectsChildTraceparent(t *testing.T) {
	cap := &captureTransport{}
	rt := withTrace(cap)
	ctx, tr := tracectx.WithRequest(context.Background(), "")
	req := httptest.NewRequest(http.MethodPost, "https://upstream.test/v1/chat/completions", nil).WithContext(ctx)
	if _, err := rt.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cap.header, "00-"+tr.TraceID+"-") {
		t.Fatalf("outbound traceparent = %q, want trace %s", cap.header, tr.TraceID)
	}
	if cap.calls != 1 {
		t.Fatalf("calls = %d", cap.calls)
	}
}

func TestTraceRoundTripperPreservesProviderTraceparent(t *testing.T) {
	cap := &captureTransport{}
	rt := withTrace(cap)
	ctx, _ := tracectx.WithRequest(context.Background(), "")
	req := httptest.NewRequest(http.MethodPost, "https://upstream.test/v1/chat/completions", nil).WithContext(ctx)
	req.Header.Set("traceparent", "00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01")
	if _, err := rt.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if cap.header != "00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01" {
		t.Fatalf("provider-set traceparent overwritten: %q", cap.header)
	}
}

func TestKeepAlivePoolEnvOverrides(t *testing.T) {
	t.Setenv("CLI2API_HTTP_MAX_IDLE_CONNS", "300")
	t.Setenv("CLI2API_HTTP_MAX_IDLE_CONNS_PER_HOST", "80")
	t.Setenv("CLI2API_HTTP_MAX_CONNS_PER_HOST", "200")
	t.Setenv("CLI2API_HTTP_IDLE_CONN_TIMEOUT", "45s")
	cfg := LoadKeepAlivePoolConfig()
	if cfg.MaxIdleConns != 300 || cfg.MaxIdleConnsPerHost != 80 || cfg.MaxConnsPerHost != 200 || cfg.IdleConnTimeout.String() != "45s" {
		t.Fatalf("pool config = %+v", cfg)
	}
}

func TestKeepAlivePoolInvalidEnvKeepsDefaults(t *testing.T) {
	t.Setenv("CLI2API_HTTP_MAX_IDLE_CONNS", "nope")
	t.Setenv("CLI2API_HTTP_MAX_IDLE_CONNS_PER_HOST", "-1")
	t.Setenv("CLI2API_HTTP_MAX_CONNS_PER_HOST", "-3")
	t.Setenv("CLI2API_HTTP_IDLE_CONN_TIMEOUT", "0")
	cfg := LoadKeepAlivePoolConfig()
	if cfg.MaxIdleConns != defaultMaxIdleConns || cfg.MaxIdleConnsPerHost != defaultMaxIdleConnsPerHost || cfg.MaxConnsPerHost != defaultMaxConnsPerHost || cfg.IdleConnTimeout != defaultIdleConnTimeout {
		t.Fatalf("pool config = %+v", cfg)
	}
}

func TestKeepAlivePoolMaxConnsPerHostZeroMeansUnlimited(t *testing.T) {
	t.Setenv("CLI2API_HTTP_MAX_CONNS_PER_HOST", "0")
	cfg := LoadKeepAlivePoolConfig()
	if cfg.MaxConnsPerHost != 0 {
		t.Fatalf("MaxConnsPerHost=%d want 0 (unlimited)", cfg.MaxConnsPerHost)
	}
	tr := &http.Transport{}
	cfg.applyTo(tr)
	if tr.MaxConnsPerHost != 0 {
		t.Fatalf("transport MaxConnsPerHost=%d want 0", tr.MaxConnsPerHost)
	}
}
