// Package transport is the single egress Factory (D7/D10).
package transport

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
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

// Client returns an *http.Client for the Effective proxy string.
func (f *Factory) Client(rawProxy string) (*http.Client, error) {
	return f.ClientWithBase(nil, rawProxy)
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
		client.Transport = tr
	}
	return &client, nil
}

// StreamClient returns a zero Client.Timeout egress client with
// ResponseHeaderTimeout on a private transport clone. SSE / long chat must
// not set Client.Timeout (it would truncate generations); header timeout is
// the only deadline on the wire wait.
func (f *Factory) StreamClient(headerTimeout time.Duration, rawProxy string) (*http.Client, error) {
	if f == nil {
		f = Default()
	}
	tr := CloneTransport()
	if headerTimeout > 0 {
		tr.ResponseHeaderTimeout = headerTimeout
	}
	base := &http.Client{Transport: tr}
	return f.ClientWithBase(base, rawProxy)
}

// EffectiveProxy merges account and global proxy settings.
func EffectiveProxy(account, global string) string {
	return Effective(account, global)
}

const replaySpillBytes = 1 << 20 // 1 MiB

// ReplayableBody buffers small bodies in memory and spills large ones to a temp file.
type ReplayableBody struct {
	r    io.ReadCloser
	buf  *bytes.Reader
	path string
	size int64
}

// NewReplayableBody wraps r. Caller must Close.
func NewReplayableBody(r io.Reader, knownSize int64) (*ReplayableBody, error) {
	if knownSize >= 0 && knownSize <= replaySpillBytes {
		data, err := io.ReadAll(io.LimitReader(r, replaySpillBytes+1))
		if err != nil {
			return nil, err
		}
		return &ReplayableBody{buf: bytes.NewReader(data), size: int64(len(data))}, nil
	}
	f, err := os.CreateTemp("", "cli2api-replay-*")
	if err != nil {
		return nil, err
	}
	n, err := io.Copy(f, r)
	if err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	return &ReplayableBody{r: f, path: f.Name(), size: n}, nil
}

func (b *ReplayableBody) Read(p []byte) (int, error) {
	if b.buf != nil {
		return b.buf.Read(p)
	}
	return b.r.Read(p)
}

func (b *ReplayableBody) Close() error {
	var err error
	if b.r != nil {
		err = b.r.Close()
	}
	if b.path != "" {
		if rem := os.Remove(b.path); rem != nil && err == nil {
			err = rem
		}
	}
	return err
}

// Replay resets the reader for a second attempt (D10).
func (b *ReplayableBody) Replay() (io.ReadCloser, error) {
	if b.buf != nil {
		_, _ = b.buf.Seek(0, io.SeekStart)
		return io.NopCloser(b.buf), nil
	}
	if b.path == "" {
		return nil, fmt.Errorf("replay unavailable")
	}
	f, err := os.Open(b.path)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// Size returns buffered size.
func (b *ReplayableBody) Size() int64 { return b.size }
