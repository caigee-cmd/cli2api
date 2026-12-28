// Package proxy is a compatibility facade for proxy URL helpers that now live
// in internal/core/transport. Prefer transport.Parse / NewTransport / Effective
// in new code; existing call sites may keep importing this package.
package proxy

import (
	"net/http"

	"github.com/caigee-cmd/cli2api/internal/core/transport"
)

type Mode = transport.Mode

const (
	ModeInherit = transport.ModeInherit
	ModeDirect  = transport.ModeDirect
	ModeProxy   = transport.ModeProxy
)

type Setting = transport.Setting

func Parse(raw string) (Setting, error)                { return transport.Parse(raw) }
func Preserve(existing, replacement string) string     { return transport.Preserve(existing, replacement) }
func Redact(raw string) string                         { return transport.Redact(raw) }
func Effective(account, global string) string          { return transport.Effective(account, global) }
func ValidateHTTPOnly(raw string) error                { return transport.ValidateHTTPOnly(raw) }
func NewTransport(raw string) (*http.Transport, error) { return transport.NewTransport(raw) }
