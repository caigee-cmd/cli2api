package webui

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

//go:embed all:static
var staticFS embed.FS

// Console assets are content-hashed by Vite (index-<hash>.js), so a long-lived
// immutable cache can never pair a stale file with a new index.html. Stable
// names (icons, manifest) get a short cache instead, and the SPA shell is
// served no-cache by the router.
const (
	hashedAssetCache = "public, max-age=31536000, immutable"
	stableAssetCache = "public, max-age=86400"
	// gzipMinBytes skips tiny files where a gzip wrapper costs more than it
	// saves (a 32-byte ETag'd icon stays identity-encoded).
	gzipMinBytes = 1024
)

// asset is one embedded console file. The gzip copy is built once at startup:
// assets are immutable for the process lifetime, so per-request compression
// would only burn CPU on the same 478 KiB stylesheet.
type asset struct {
	raw   []byte
	gzip  []byte
	etag  string
	ctype string
}

type assetsheet struct {
	files map[string]*asset
	index []byte
}

var (
	assetsOnce sync.Once
	assets     *assetsheet
)

func defaultAssets() *assetsheet {
	assetsOnce.Do(func() {
		loaded, err := loadAssets()
		if err != nil {
			// The embed is part of the binary; a failure is a build defect, not
			// runtime input. Match the previous fs.Sub panic contract.
			panic(err)
		}
		assets = loaded
	})
	return assets
}

func loadAssets() (*assetsheet, error) {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}
	out := &assetsheet{files: make(map[string]*asset, 128)}
	err = fs.WalkDir(sub, ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		raw, readErr := fs.ReadFile(sub, name)
		if readErr != nil {
			return readErr
		}
		out.files[name] = &asset{
			raw:   raw,
			gzip:  gzipAsset(raw),
			etag:  assetETag(raw),
			ctype: assetContentType(name),
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	index, ok := out.files["index.html"]
	if !ok || len(index.raw) == 0 {
		return nil, fs.ErrNotExist
	}
	out.index = index.raw
	return out, nil
}

func gzipAsset(raw []byte) []byte {
	if len(raw) < gzipMinBytes {
		return nil
	}
	var buf bytes.Buffer
	buf.Grow(len(raw) / 3)
	writer, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil
	}
	if _, err := writer.Write(raw); err != nil {
		return nil
	}
	if err := writer.Close(); err != nil {
		return nil
	}
	if buf.Len() >= len(raw) {
		return nil
	}
	return buf.Bytes()
}

func assetETag(raw []byte) string {
	sum := sha256.Sum256(raw)
	// Weak validator: the same resource has identity and gzip representations,
	// and a strong ETag would let a shared cache hand a gzip body to a client
	// that did not negotiate it.
	return `W/"` + hex.EncodeToString(sum[:8]) + `"`
}

var contentTypeByExt = map[string]string{
	".css":         "text/css; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".html":        "text/html; charset=utf-8",
	".json":        "application/json",
	".map":         "application/json",
	".svg":         "image/svg+xml",
	".webp":        "image/webp",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".gif":         "image/gif",
	".ico":         "image/x-icon",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
	".ttf":         "font/ttf",
	".txt":         "text/plain; charset=utf-8",
	".webmanifest": "application/manifest+json",
}

func assetContentType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if ctype, ok := contentTypeByExt[ext]; ok {
		return ctype
	}
	if ctype := mime.TypeByExtension(ext); ctype != "" {
		return ctype
	}
	return "application/octet-stream"
}

// Handler serves the embedded console files with cache validators and
// precompressed bodies instead of re-reading embed.FS on every request.
func Handler() http.Handler {
	return defaultAssets()
}

func (a *assetsheet) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	file := a.files[name]
	if file == nil {
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", hashedAssetCache)
	} else {
		w.Header().Set("Cache-Control", stableAssetCache)
	}
	w.Header().Set("ETag", file.etag)
	w.Header().Set("Content-Type", file.ctype)
	if etagMatches(r.Header.Get("If-None-Match"), file.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body := file.raw
	if file.gzip != nil {
		w.Header().Add("Vary", "Accept-Encoding")
		if acceptsGzip(r.Header.Get("Accept-Encoding")) {
			w.Header().Set("Content-Encoding", "gzip")
			body = file.gzip
		}
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

func etagMatches(header, etag string) bool {
	if header == "" {
		return false
	}
	if header == "*" {
		return true
	}
	want := strings.TrimPrefix(strings.TrimSpace(etag), "W/")
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		candidate = strings.TrimPrefix(candidate, "W/")
		if candidate == want {
			return true
		}
	}
	return false
}

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		encoding, params, _ := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(encoding), "gzip") {
			continue
		}
		// An explicit q=0 opts out; "gzip;q=0.5" still accepts. Only the q
		// parameter is inspected, so a fractional value is parsed as a number
		// instead of matching a prefix.
		for _, param := range strings.Split(params, ";") {
			key, value, ok := strings.Cut(param, "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(key), "q") {
				continue
			}
			if quality, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil && quality <= 0 {
				return false
			}
		}
		return true
	}
	return false
}

// IndexHTML returns a copy of the SPA shell so callers cannot mutate the
// embedded bytes other requests will serve.
func IndexHTML() ([]byte, error) {
	index := defaultAssets().index
	out := make([]byte, len(index))
	copy(out, index)
	return out, nil
}
