package transport

import (
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Default egress keep-alive pool sizes. Go's default MaxIdleConnsPerHost is 2;
// personal multi-account gateways open far more concurrent upstream turns.
// MaxConnsPerHost caps active+idle dials per host so a burst cannot open an
// unbounded connection queue against one upstream; 0 means unlimited.
const (
	defaultMaxIdleConns        = 256
	defaultMaxIdleConnsPerHost = 64
	defaultMaxConnsPerHost     = 128
	defaultIdleConnTimeout     = 90 * time.Second

	envMaxIdleConns        = "CLI2API_HTTP_MAX_IDLE_CONNS"
	envMaxIdleConnsPerHost = "CLI2API_HTTP_MAX_IDLE_CONNS_PER_HOST"
	envMaxConnsPerHost     = "CLI2API_HTTP_MAX_CONNS_PER_HOST"
	envIdleConnTimeout     = "CLI2API_HTTP_IDLE_CONN_TIMEOUT"
)

// KeepAlivePoolConfig tunes the shared egress http.Transport. Zero values are
// replaced by defaults by applyTo, except MaxConnsPerHost where 0 means
// unlimited (Go Transport semantics).
type KeepAlivePoolConfig struct {
	MaxIdleConns        int
	MaxIdleConnsPerHost int
	MaxConnsPerHost     int
	IdleConnTimeout     time.Duration
}

// LoadKeepAlivePoolConfig reads pool tunables from the environment. Values
// that are absent or invalid keep the conservative defaults rather than
// breaking process startup over a tuning knob.
func LoadKeepAlivePoolConfig() KeepAlivePoolConfig {
	return KeepAlivePoolConfig{
		MaxIdleConns:        positiveIntEnv(envMaxIdleConns, defaultMaxIdleConns),
		MaxIdleConnsPerHost: positiveIntEnv(envMaxIdleConnsPerHost, defaultMaxIdleConnsPerHost),
		MaxConnsPerHost:     nonNegativeIntEnv(envMaxConnsPerHost, defaultMaxConnsPerHost),
		IdleConnTimeout:     durationEnv(envIdleConnTimeout, defaultIdleConnTimeout),
	}
}

func positiveIntEnv(name string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

// nonNegativeIntEnv accepts 0 (unlimited for MaxConnsPerHost). Negative or
// unparsable values keep the fallback.
func nonNegativeIntEnv(name string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return fallback
	}
	return n
}

func durationEnv(name string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	// Bare integers are seconds, matching the other duration knobs.
	if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return fallback
}

func (c KeepAlivePoolConfig) applyTo(t *http.Transport) {
	if t == nil {
		return
	}
	t.MaxIdleConns = c.MaxIdleConns
	t.MaxIdleConnsPerHost = c.MaxIdleConnsPerHost
	t.MaxConnsPerHost = c.MaxConnsPerHost
	t.IdleConnTimeout = c.IdleConnTimeout
	t.ForceAttemptHTTP2 = true
}

// Shared keep-alive pool for egress.
var (
	sharedOnce sync.Once
	sharedRT   http.RoundTripper

	defaultFactoryOnce sync.Once
	defaultFactory     *Factory
)

// SharedRoundTripper returns the process-wide keep-alive RoundTripper.
func SharedRoundTripper() http.RoundTripper {
	sharedOnce.Do(func() {
		sharedRT = withTrace(cloneKeepAliveTransport(http.DefaultTransport))
	})
	return sharedRT
}

// TuneDefaultTransport applies the same pool settings to http.DefaultTransport
// so any remaining stdlib default client shares the configured limits instead
// of keeping Go's two-idle-connections-per-host default.
func TuneDefaultTransport() {
	cfg := LoadKeepAlivePoolConfig()
	if t, ok := http.DefaultTransport.(*http.Transport); ok && t != nil {
		cfg.applyTo(t)
	}
}

func cloneKeepAliveTransport(rt http.RoundTripper) *http.Transport {
	cfg := LoadKeepAlivePoolConfig()
	if t, ok := rt.(*http.Transport); ok && t != nil {
		cloned := t.Clone()
		cfg.applyTo(cloned)
		return cloned
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok || base == nil {
		cloned := &http.Transport{}
		cfg.applyTo(cloned)
		return cloned
	}
	cloned := base.Clone()
	cfg.applyTo(cloned)
	return cloned
}

// Default returns the process-wide egress Factory (D7/D10 production entry).
func Default() *Factory {
	defaultFactoryOnce.Do(func() {
		defaultFactory = NewFactory()
	})
	return defaultFactory
}
