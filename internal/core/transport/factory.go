// Package transport is the single egress Factory (D7/D10).
package transport

import (
	"net/http"
)

// Fingerprint names a TLS/header profile.
type Fingerprint string

const (
	FingerprintDefault Fingerprint = "default"
	FingerprintChrome  Fingerprint = "chrome"
	FingerprintCLI     Fingerprint = "cli"
)

// Factory builds HTTP clients that always honor Effective proxy settings.
type Factory struct {
	transports TransportCache
	base       *http.Client
}

// NewFactory returns a Factory with the shared keep-alive base client.
func NewFactory() *Factory {
	return &Factory{base: &http.Client{Transport: SharedRoundTripper()}}
}

// ClientWithBase clones timeout / CheckRedirect from base (when non-nil) and
// applies the Effective proxy transport. Production provider httpClient paths
// use this so redirect policy and deadlines stay on the caller while egress
// proxying goes through one Factory.
func (f *Factory) ClientWithBase(base *http.Client, rawProxy string) (*http.Client, error) {
	if f == nil {
		f = Default()
	}
	client := http.Client{Transport: SharedRoundTripper()}
	if f.base != nil && f.base.Transport != nil {
		client.Transport = f.base.Transport
	}
	if base != nil {
		client.Timeout = base.Timeout
		client.CheckRedirect = base.CheckRedirect
		if base.Transport != nil && rawProxy == "" {
			// No proxy override: keep the caller's transport (tests inject fakes).
			client.Transport = base.Transport
		}
	}
	tr, err := f.transports.Get(rawProxy)
	if err != nil {
		return nil, err
	}
	if tr != nil {
		client.Transport = withTrace(tr)
	}
	return &client, nil
}

// EffectiveProxy merges account and global proxy settings.
func EffectiveProxy(account, global string) string {
	return Effective(account, global)
}
