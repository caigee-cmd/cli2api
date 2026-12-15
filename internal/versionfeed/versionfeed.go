// Package versionfeed discovers upstream client versions from public release
// feeds and pins the last known-good value for provider catalog requests.
//
// It is intentionally conservative:
//   - built-in constants remain the fallback when no feed is reachable;
//   - only semver-newer feed versions are promoted (a malformed/older response
//     can never move the advertised version backwards);
//   - an explicitly configured environment override always wins and is never
//     auto-rejected;
//   - callers report catalog success/failure. A candidate that fails while the
//     pinned fallback succeeds is rejected for a cooldown window.
//
// The package has no provider/account dependency and never performs chat
// requests itself; provider adapters decide which read-only headers consume
// it.
package versionfeed

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultTTL is how often a successful feed is rechecked in the background.
const DefaultTTL = 6 * time.Hour

// FailureTTL bounds how long a rejected candidate is skipped.
const FailureTTL = 12 * time.Hour

const maxFeedBody = 1 << 20

// VersionInfo is a feed release. Code is an optional platform build/version
// code for providers whose headers carry both a marketing version and an
// internal build number.
type VersionInfo struct {
	Version string
	Code    string
}

// Source returns the current stable release advertised by a feed.
type Source interface {
	Latest(ctx context.Context) (VersionInfo, error)
}

// SourceFunc adapts a function to Source.
type SourceFunc func(ctx context.Context) (VersionInfo, error)

// Latest implements Source.
func (f SourceFunc) Latest(ctx context.Context) (VersionInfo, error) { return f(ctx) }

// NPMSource reads an npm registry dist-tag document (`/{package}/{tag}`).
type NPMSource struct {
	Package string
	Tag     string
	BaseURL string
	Client  *http.Client
}

// Latest implements Source.
func (s NPMSource) Latest(ctx context.Context) (VersionInfo, error) {
	pkg := strings.TrimSpace(s.Package)
	if pkg == "" {
		return VersionInfo{}, fmt.Errorf("versionfeed: empty npm package")
	}
	tag := strings.TrimSpace(s.Tag)
	if tag == "" {
		tag = "latest"
	}
	client := s.Client
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}
	base := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if base == "" {
		base = "https://registry.npmjs.org"
	}
	url := base + "/" + escapePackage(pkg) + "/" + tag
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return VersionInfo{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return VersionInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return VersionInfo{}, fmt.Errorf("npm feed %s returned HTTP %d", pkg, resp.StatusCode)
	}
	var doc struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxFeedBody)).Decode(&doc); err != nil {
		return VersionInfo{}, fmt.Errorf("decode npm feed %s: %w", pkg, err)
	}
	v, err := Normalize(doc.Version)
	if err != nil {
		return VersionInfo{}, fmt.Errorf("npm feed %s returned invalid version %q", pkg, doc.Version)
	}
	return VersionInfo{Version: v}, nil
}

func escapePackage(pkg string) string {
	parts := strings.Split(pkg, "/")
	for i, part := range parts {
		parts[i] = urlPathEscape(part)
	}
	return strings.Join(parts, "/")
}

// Manager owns per-channel state. The zero value is not usable; use New or
// the package Default manager.
type Manager struct {
	mu       sync.Mutex
	channels map[string]*channel
	locks    map[string]*sync.Mutex
	client   *http.Client
}

type channel struct {
	key      string
	fallback string
	code     string
	source   Source
	ttl      time.Duration

	current    string
	checkedAt  time.Time
	lastErr    string
	rejected   map[string]time.Time
	envVersion string
	envCode    string
}

// Option configures a registered channel.
type Option func(*channel)

// WithCode supplies the fallback build/version code.
func WithCode(code string) Option {
	return func(c *channel) { c.code = strings.TrimSpace(code) }
}

// WithTTL overrides the successful refresh interval.
func WithTTL(ttl time.Duration) Option {
	return func(c *channel) {
		if ttl > 0 {
			c.ttl = ttl
		}
	}
}

// New creates an empty manager.
func New() *Manager {
	return &Manager{
		channels: map[string]*channel{},
		locks:    map[string]*sync.Mutex{},
		client:   &http.Client{Timeout: 8 * time.Second},
	}
}

// Default is the process-wide registry used by provider adapters.
var Default = New()

// Register declares a version channel. The fallback is the shipped constant;
// source may be nil for env-only channels.
func (m *Manager) Register(key, fallback string, source Source, opts ...Option) {
	if m == nil {
		return
	}
	key = NormalizeKey(key)
	fallback, _ = Normalize(fallback)
	m.mu.Lock()
	defer m.mu.Unlock()
	c := &channel{
		key:        key,
		fallback:   fallback,
		current:    fallback,
		source:     source,
		ttl:        DefaultTTL,
		rejected:   map[string]time.Time{},
		envVersion: os.Getenv(EnvName(key)),
		envCode:    os.Getenv(EnvCodeName(key)),
	}
	for _, opt := range opts {
		opt(c)
	}
	if v, err := Normalize(c.envVersion); err == nil && v != "" {
		c.envVersion = v
	} else {
		c.envVersion = ""
	}
	m.channels[key] = c
	m.locks[key] = &sync.Mutex{}
}

// Register is the Default manager shortcut.
func Register(key, fallback string, source Source, opts ...Option) {
	Default.Register(key, fallback, source, opts...)
}

// EnvName returns the override variable for a channel:
// CLI2API_<UPPER_SNAKE_KEY>_VERSION.
func EnvName(key string) string {
	return "CLI2API_" + envKey(key) + "_VERSION"
}

// EnvCodeName returns the optional build-code override variable.
func EnvCodeName(key string) string {
	return "CLI2API_" + envKey(key) + "_CODE"
}

func envKey(key string) string {
	key = NormalizeKey(key)
	var b strings.Builder
	for _, r := range key {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.ToUpper(strings.Trim(b.String(), "_"))
}

// NormalizeKey canonicalizes a channel id.
func NormalizeKey(key string) string {
	return strings.ToLower(strings.TrimSpace(key))
}

// Get returns the version to send. It never blocks on the network: env
// override, last promoted feed version, or the shipped fallback. Rejected
// candidates are skipped until their cooldown expires.
func (m *Manager) Get(key string) string {
	if m == nil {
		return ""
	}
	key = NormalizeKey(key)
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.channels[key]
	if !ok {
		return ""
	}
	if v := m.envVersion(key); v != "" {
		return v
	}
	now := time.Now()
	if v := c.current; v != "" && !c.isRejected(v, now) {
		return v
	}
	return c.fallback
}

// Get is the Default manager shortcut.
func Get(key string) string { return Default.Get(key) }

// Code returns the optional build code (or its env override).
func (m *Manager) Code(key string) string {
	if m == nil {
		return ""
	}
	key = NormalizeKey(key)
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.channels[key]
	if !ok {
		return ""
	}
	if v := strings.TrimSpace(os.Getenv(EnvCodeName(key))); v != "" {
		return v
	}
	return c.code
}

func (m *Manager) envVersion(key string) string {
	v := strings.TrimSpace(os.Getenv(EnvName(key)))
	if v == "" {
		return ""
	}
	if normalized, err := Normalize(v); err == nil && normalized != "" {
		return normalized
	}
	return v
}

// Code is the Default manager shortcut.
func Code(key string) string { return Default.Code(key) }

// IsExplicit reports whether an environment override pins the channel.
func (m *Manager) IsExplicit(key string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.channels[NormalizeKey(key)]
	return ok && m.envVersion(NormalizeKey(key)) != ""
}

// WarmAsync starts a background feed refresh unless one ran within TTL. It is
// safe to call on every catalog request; refresh is single-flight.
func (m *Manager) WarmAsync(key string) {
	if m == nil {
		return
	}
	key = NormalizeKey(key)
	m.mu.Lock()
	c, ok := m.channels[key]
	if !ok || c.source == nil || m.envVersion(key) != "" {
		m.mu.Unlock()
		return
	}
	ttl := c.ttl
	fresh := !c.checkedAt.IsZero() && time.Since(c.checkedAt) < ttl
	m.mu.Unlock()
	if fresh {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = m.Refresh(ctx, key)
	}()
}

// WarmAsync is the Default manager shortcut.
func WarmAsync(key string) { Default.WarmAsync(key) }

// Refresh synchronously queries the feed and promotes a newer version.
func (m *Manager) Refresh(ctx context.Context, key string) error {
	if m == nil {
		return nil
	}
	key = NormalizeKey(key)
	m.mu.Lock()
	c, ok := m.channels[key]
	lock := m.locks[key]
	m.mu.Unlock()
	if !ok || c == nil {
		return fmt.Errorf("versionfeed: unknown channel %q", key)
	}
	if c.source == nil {
		return nil
	}
	lock.Lock()
	defer lock.Unlock()

	info, err := c.source.Latest(ctx)
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	c.checkedAt = now
	if err != nil {
		c.lastErr = err.Error()
		return err
	}
	c.lastErr = ""
	if info.Code != "" && c.code == "" {
		c.code = strings.TrimSpace(info.Code)
	}
	if newerThan(info.Version, c.current) && !c.isRejected(info.Version, now) {
		c.current = info.Version
	}
	return nil
}

// ReportCatalogResult records whether a provider catalog request using v
// succeeded. A failed auto-discovered candidate is rejected so subsequent
// Get calls return the fallback; explicit env pins are never auto-rejected.
func (m *Manager) ReportCatalogResult(key, version string, ok bool) {
	if m == nil {
		return
	}
	key = NormalizeKey(key)
	v, err := Normalize(version)
	if err != nil || v == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c, exists := m.channels[key]
	if !exists || m.envVersion(key) != "" {
		return
	}
	now := time.Now()
	if ok {
		delete(c.rejected, v)
		if newerThan(v, c.current) {
			c.current = v
		}
		return
	}
	// Never reject the shipped fallback: it is the recovery value.
	if v == c.fallback {
		return
	}
	c.rejected[v] = now.Add(FailureTTL)
	if c.current == v {
		c.current = c.fallback
	}
}

// ReportCatalogResult is the Default manager shortcut.
func ReportCatalogResult(key, version string, ok bool) {
	Default.ReportCatalogResult(key, version, ok)
}

// Status is a redacted snapshot for tests/diagnostics.
type Status struct {
	Key       string    `json:"key"`
	Fallback  string    `json:"fallback"`
	Current   string    `json:"current"`
	Code      string    `json:"code,omitempty"`
	Explicit  bool      `json:"explicit"`
	CheckedAt time.Time `json:"checked_at,omitempty"`
	LastError string    `json:"last_error,omitempty"`
}

// Snapshot returns channel state.
func (m *Manager) Snapshot() []Status {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Status, 0, len(m.channels))
	for _, c := range m.channels {
		out = append(out, Status{
			Key:       c.key,
			Fallback:  c.fallback,
			Current:   c.current,
			Code:      c.code,
			Explicit:  m.envVersion(c.key) != "",
			CheckedAt: c.checkedAt,
			LastError: c.lastErr,
		})
	}
	return out
}

func (c *channel) isRejected(v string, now time.Time) bool {
	until, bad := c.rejected[v]
	if !bad {
		return false
	}
	if now.After(until) {
		delete(c.rejected, v)
		return false
	}
	return true
}

var semverRe = regexp.MustCompile(`^v?(\d+)(?:\.(\d+))?(?:\.(\d+))?(?:[-+].*)?$`)

// Normalize trims a leading v and build/prerelease suffix for comparison while
// preserving the numeric core. Returns an error for unparseable feeds.
func Normalize(v string) (string, error) {
	v = strings.TrimSpace(v)
	m := semverRe.FindStringSubmatch(v)
	if m == nil {
		return "", fmt.Errorf("invalid semver %q", v)
	}
	parts := make([]string, 0, 3)
	for _, p := range m[1:4] {
		if p == "" {
			p = "0"
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return "", err
		}
		parts = append(parts, strconv.Itoa(n))
	}
	return strings.Join(parts, "."), nil
}

// newerThan reports a > b. Unparseable b is treated as older so a valid feed
// can replace a non-numeric shipped identifier; equal is not newer.
func newerThan(a, b string) bool {
	na, errA := Normalize(a)
	if errA != nil {
		return false
	}
	nb, errB := Normalize(b)
	if errB != nil {
		return true
	}
	pa := strings.Split(na, ".")
	pb := strings.Split(nb, ".")
	for i := 0; i < 3; i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x > y
		}
	}
	return false
}

func urlPathEscape(s string) string {
	// npm scoped package names keep their slash; path escaping leaves it.
	return strings.ReplaceAll(s, " ", "%20")
}
