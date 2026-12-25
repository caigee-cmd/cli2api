package transport

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	socksproxy "golang.org/x/net/proxy"
)

// Mode is how a proxy setting resolves relative to the process default.
type Mode int

const (
	ModeInherit Mode = iota
	ModeDirect
	ModeProxy
)

// socksHandshakeTimeout bounds the TCP connect to the SOCKS proxy plus the
// SOCKS5 negotiation. Without it a stalled proxy with no caller deadline would
// leave the dial (and the standard library's fallback goroutine) blocked.
const socksHandshakeTimeout = 30 * time.Second

// socksDialContext dials through a SOCKS dialer using a context. Dialers that
// implement socksproxy.ContextDialer honour cancellation directly; the fallback
// closes a connection that arrives after the context is cancelled.
func socksDialContext(ctx context.Context, dialer socksproxy.Dialer, network, address string) (net.Conn, error) {
	if contextDialer, ok := dialer.(socksproxy.ContextDialer); ok {
		return contextDialer.DialContext(ctx, network, address)
	}
	type result struct {
		conn net.Conn
		err  error
	}
	done := make(chan result, 1)
	go func() {
		conn, err := dialer.Dial(network, address)
		done <- result{conn: conn, err: err}
	}()
	select {
	case <-ctx.Done():
		go func() {
			if r := <-done; r.conn != nil {
				_ = r.conn.Close()
			}
		}()
		return nil, ctx.Err()
	case r := <-done:
		if r.err == nil && ctx.Err() != nil {
			_ = r.conn.Close()
			return nil, ctx.Err()
		}
		return r.conn, r.err
	}
}

// Setting is a parsed proxy configuration.
type Setting struct {
	Raw  string
	Mode Mode
	URL  *url.URL
}

// Parse accepts inherit (empty), direct/none, or http(s)/socks5(h) URLs.
func Parse(raw string) (Setting, error) {
	raw = strings.TrimSpace(raw)
	setting := Setting{Raw: raw}
	if raw == "" {
		return setting, nil
	}
	if strings.EqualFold(raw, "direct") || strings.EqualFold(raw, "none") {
		setting.Mode = ModeDirect
		return setting, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return Setting{Raw: raw}, fmt.Errorf("proxy URL must include a supported scheme and host")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "socks5", "socks5h":
		setting.Mode = ModeProxy
		setting.URL = parsed
		return setting, nil
	default:
		return Setting{Raw: raw}, fmt.Errorf("unsupported proxy scheme %q", parsed.Scheme)
	}
}

// Preserve keeps the stored secret when the console posts a redacted value back.
func Preserve(existing, replacement string) string {
	existing = strings.TrimSpace(existing)
	replacement = strings.TrimSpace(replacement)
	if existing != "" && Redact(existing) == replacement {
		return existing
	}
	return replacement
}

// Redact masks proxy URL passwords for console display.
func Redact(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "direct") || strings.EqualFold(raw, "none") {
		return raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User == nil {
		return raw
	}
	parsed.User = url.UserPassword(parsed.User.Username(), "******")
	return parsed.String()
}

// Effective prefers a non-empty account proxy over the process global.
func Effective(account, global string) string {
	if strings.TrimSpace(account) != "" {
		return strings.TrimSpace(account)
	}
	return strings.TrimSpace(global)
}

// ValidateHTTPOnly rejects SOCKS proxies while still accepting http(s),
// direct, none, and the empty (inherit) value. Child-process providers such
// as Qoder cannot route every cloud request through a SOCKS dialer, so their
// proxy settings must stay within the http(s) boundary.
func ValidateHTTPOnly(raw string) error {
	setting, err := Parse(raw)
	if err != nil {
		return err
	}
	if setting.Mode != ModeProxy {
		return nil
	}
	switch strings.ToLower(setting.URL.Scheme) {
	case "http", "https":
		return nil
	default:
		return fmt.Errorf("this proxy setting only supports http(s), direct, or none")
	}
}

// NewTransport builds an *http.Transport for raw. Inherit (empty) yields (nil, nil).
func NewTransport(raw string) (*http.Transport, error) {
	setting, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	if setting.Mode == ModeInherit {
		return nil, nil
	}
	tr, ok := http.DefaultTransport.(*http.Transport)
	if !ok || tr == nil {
		tr = &http.Transport{}
	} else {
		tr = tr.Clone()
	}
	switch setting.Mode {
	case ModeDirect:
		tr.Proxy = nil
	case ModeProxy:
		if setting.URL.Scheme == "socks5" || setting.URL.Scheme == "socks5h" {
			var auth *socksproxy.Auth
			if setting.URL.User != nil {
				password, _ := setting.URL.User.Password()
				auth = &socksproxy.Auth{User: setting.URL.User.Username(), Password: password}
			}
			// The forward dialer dials the SOCKS proxy itself; use a
			// context-aware dialer so a dead proxy aborts on cancellation
			// instead of hanging in the standard library's goroutine fallback.
			dialer, err := socksproxy.SOCKS5("tcp", setting.URL.Host, auth, &net.Dialer{})
			if err != nil {
				return nil, fmt.Errorf("create SOCKS5 proxy: %w", err)
			}
			tr.Proxy = nil
			tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				// Bound the TCP connect + SOCKS handshake even when the caller
				// passes a context without a deadline, so a stalled proxy
				// cannot hold the dial (and its goroutine) open forever.
				handshakeCtx, cancel := context.WithTimeout(ctx, socksHandshakeTimeout)
				defer cancel()
				return socksDialContext(handshakeCtx, dialer, network, address)
			}
		} else {
			tr.Proxy = http.ProxyURL(setting.URL)
		}
	}
	return tr, nil
}
