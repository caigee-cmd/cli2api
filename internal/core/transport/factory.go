// Package transport is the single egress Factory (D7/D10).
package transport

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"

	proxyutil "github.com/caigee-cmd/cli2api/internal/proxy"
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
	transports proxyutil.TransportCache
	base       *http.Client
}

// NewFactory returns a Factory with a shared base client.
func NewFactory() *Factory {
	return &Factory{base: &http.Client{}}
}

// Client returns an *http.Client for the Effective proxy string.
func (f *Factory) Client(rawProxy string) (*http.Client, error) {
	if f == nil {
		f = NewFactory()
	}
	client := *f.base
	tr, err := f.transports.Get(rawProxy)
	if err != nil {
		return nil, err
	}
	if tr != nil {
		client.Transport = tr
	}
	return &client, nil
}

// EffectiveProxy merges account and global proxy settings.
func EffectiveProxy(account, global string) string {
	return proxyutil.Effective(account, global)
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
