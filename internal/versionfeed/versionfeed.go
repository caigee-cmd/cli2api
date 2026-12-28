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
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultTTL is how often a successful feed is rechecked in the background.
const DefaultTTL = 6 * time.Hour

// FailureTTL bounds how long a rejected candidate is skipped.
const FailureTTL = 12 * time.Hour

// FailureRetry is the short backoff after a feed read fails. Without it one
// transient network error would suppress discovery for the full DefaultTTL.
const FailureRetry = time.Minute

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
		// Refuse redirects: a compromised registry response must not bounce
		// the feed client onto metadata or private endpoints.
		client = &http.Client{
			Timeout: 8 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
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
	req.Header.Set("User-Agent", "cli2api-versionfeed/1")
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
	raw := strings.TrimSpace(doc.Version)
	if _, err := Normalize(raw); err != nil {
		return VersionInfo{}, fmt.Errorf("npm feed %s returned invalid version %q", pkg, doc.Version)
	}
	// Keep the raw string: Refresh needs the prerelease suffix to decide
	// whether this is a stable release. Normalize is only a validity check.
	return VersionInfo{Version: raw}, nil
}

func escapePackage(pkg string) string {
	parts := strings.Split(pkg, "/")
	for i, part := range parts {
		parts[i] = urlPathEscape(part)
	}
	return strings.Join(parts, "/")
}

// PromoteHook is invoked after a channel's current version moves forward.
// Callers typically expire Pool L0 for accounts on that channel and force a
// catalog refresh so the next projection uses the newest client identity.
type PromoteHook func(channel, version string)

// Manager owns per-channel state. The zero value is not usable; use New or
// the package Default manager.
type Manager struct {
	mu        sync.Mutex
	channels  map[string]*channel
	locks     map[string]*sync.Mutex
	onPromote PromoteHook
}

type channel struct {
	key      string
	fallback string
	code     string
	source   Source
	ttl      time.Duration

	current   string
	checkedAt time.Time
	nextCheck time.Time
	verified  string
	lastErr   string
	rejected  map[string]time.Time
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
	// Keep the shipped constant verbatim: provider code compares Get against
	// its own constant, and normalizing 1.2 to 1.2.0 here would make an
	// identical client identity look like a different release.
	fallback = strings.TrimSpace(fallback)
	m.mu.Lock()
	defer m.mu.Unlock()
	c := &channel{
		key:      key,
		fallback: fallback,
		current:  fallback,
		source:   source,
		ttl:      DefaultTTL,
		rejected: map[string]time.Time{},
	}
	for _, opt := range opts {
		opt(c)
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

// envVersion returns the explicit override verbatim. A pinned value is the
// operator's exact client identity, so it must not be normalized: a prerelease
// or build suffix changes what the provider sees.
func (m *Manager) envVersion(key string) string {
	return strings.TrimSpace(os.Getenv(EnvName(key)))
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
	now := time.Now()
	m.mu.Lock()
	c, ok := m.channels[key]
	if !ok || c.source == nil || m.envVersion(key) != "" {
		m.mu.Unlock()
		return
	}
	if now.Before(c.nextCheck) {
		m.mu.Unlock()
		return
	}
	// Reserve the slot so a burst of catalog requests starts one feed read, not
	// one per request. Refresh replaces this with the real success/failure time.
	c.nextCheck = now.Add(c.ttl)
	m.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = m.Refresh(ctx, key)
	}()
}

// WarmAsync is the Default manager shortcut.
func WarmAsync(key string) { Default.WarmAsync(key) }

// SetPromoteHook registers a callback for successful version promotions.
func (m *Manager) SetPromoteHook(hook PromoteHook) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.onPromote = hook
	m.mu.Unlock()
}

// SetPromoteHook is the Default manager shortcut.
func SetPromoteHook(hook PromoteHook) { Default.SetPromoteHook(hook) }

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
	c.checkedAt = now
	if err != nil {
		c.lastErr = err.Error()
		c.nextCheck = now.Add(FailureRetry)
		m.mu.Unlock()
		return err
	}
	v, normalizeErr := Normalize(info.Version)
	if normalizeErr != nil || v == "" {
		c.lastErr = fmt.Sprintf("feed returned invalid version %q", info.Version)
		c.nextCheck = now.Add(FailureRetry)
		m.mu.Unlock()
		return fmt.Errorf("versionfeed: channel %q feed returned invalid version %q", key, info.Version)
	}
	c.lastErr = ""
	c.nextCheck = now.Add(c.ttl)
	if isPrerelease(info.Version) {
		// latest tags occasionally point at a preview build. Normalize would drop
		// the suffix and promote the preview as a stable release, so skip it.
		m.mu.Unlock()
		return nil
	}
	if code := strings.TrimSpace(info.Code); code != "" {
		c.code = code
	}
	promoted := ""
	hook := m.onPromote
	if newerThan(v, c.current) && !c.isRejected(v, now) {
		c.current = v
		c.verified = ""
		promoted = v
	}
	m.mu.Unlock()
	if promoted != "" && hook != nil {
		hook(key, promoted)
	}
	return nil
}

// MarkVerified records that a discovered version produced an acceptable
// catalog. Callers use it to skip an expensive comparison on later refreshes.
func (m *Manager) MarkVerified(key, version string) {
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
	c, ok := m.channels[key]
	if !ok || m.envVersion(key) != "" {
		return
	}
	c.verified = v
}

// IsVerified reports whether version already passed the caller's catalog
// quality check.
func (m *Manager) IsVerified(key, version string) bool {
	if m == nil {
		return false
	}
	key = NormalizeKey(key)
	v, err := Normalize(version)
	if err != nil || v == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.channels[key]
	return ok && c.verified == v
}

// MarkVerified is the Default manager shortcut.
func MarkVerified(key, version string) { Default.MarkVerified(key, version) }

// IsVerified is the Default manager shortcut.
func IsVerified(key, version string) bool { return Default.IsVerified(key, version) }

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
	// Never reject the shipped fallback: it is the recovery value. Compare the
	// normalized forms because the shipped constant may be shorter (1.2 vs
	// 1.2.0).
	if fallback, err := Normalize(c.fallback); err == nil && fallback == v {
		return
	}
	c.rejected[v] = now.Add(FailureTTL)
	if c.verified == v {
		c.verified = ""
	}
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
	Verified  bool      `json:"verified"`
	CheckedAt time.Time `json:"checked_at,omitempty"`
	LastError string    `json:"last_error,omitempty"`
}

// Snapshot returns channel state in a stable key order.
func (m *Manager) Snapshot() []Status {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Status, 0, len(m.channels))
	for _, c := range m.channels {
		verified := false
		if c.verified != "" {
			if current, err := Normalize(c.current); err == nil {
				verified = current == c.verified
			}
		}
		out = append(out, Status{
			Key:       c.key,
			Fallback:  c.fallback,
			Current:   c.current,
			Code:      c.code,
			Explicit:  m.envVersion(c.key) != "",
			Verified:  verified,
			CheckedAt: c.checkedAt,
			LastError: c.lastErr,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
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

var semverRe = regexp.MustCompile(`^[vV]?(\d+)(?:\.(\d+))?(?:\.(\d+))?(?:[-+].*)?$`)

// isPrerelease reports a semver prerelease suffix (a dash after the numeric
// core). Build metadata (`+sha`) is not a prerelease.
func isPrerelease(v string) bool {
	return strings.Contains(strings.TrimSpace(v), "-")
}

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
