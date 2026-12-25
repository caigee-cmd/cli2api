package server

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/endpoint"
)

// resolveConsoleAPIRequest negotiates the console API version and rewrites the
// versioned prefix onto the existing handler routes. The legacy /api/* prefix
// remains accepted for one compatibility window.
func resolveConsoleAPIRequest(r *http.Request) (*http.Request, bool, error) {
	if r == nil || r.URL == nil {
		return r, false, nil
	}
	path := r.URL.Path
	requested := normalizeConsoleAPIVersion(r.Header.Get(endpoint.ConsoleAPIVersionHeader))

	if path == endpoint.ConsoleAPIVersionPrefix || strings.HasPrefix(path, endpoint.ConsoleAPIVersionPrefix+"/") {
		if requested != "" && requested != endpoint.ConsoleAPIVersion {
			return nil, true, fmt.Errorf("unsupported console API version %q; supported version is %s", requested, endpoint.ConsoleAPIVersion)
		}
		clone := r.Clone(r.Context())
		urlCopy := *r.URL
		urlCopy.Path = "/api" + strings.TrimPrefix(path, endpoint.ConsoleAPIVersionPrefix)
		urlCopy.RawPath = ""
		clone.URL = &urlCopy
		return clone, true, nil
	}

	if strings.HasPrefix(path, "/api/v") && len(path) > len("/api/v") && path[len("/api/v")] >= '0' && path[len("/api/v")] <= '9' {
		segment := strings.TrimPrefix(path, "/api/v")
		if slash := strings.IndexByte(segment, '/'); slash >= 0 {
			segment = segment[:slash]
		}
		if normalizeConsoleAPIVersion(segment) != endpoint.ConsoleAPIVersion {
			return nil, true, fmt.Errorf("unsupported console API version %q; supported version is %s", segment, endpoint.ConsoleAPIVersion)
		}
	}

	if path == "/api" || strings.HasPrefix(path, "/api/") {
		if requested != "" && requested != endpoint.ConsoleAPIVersion {
			return nil, true, fmt.Errorf("unsupported console API version %q; supported version is %s", requested, endpoint.ConsoleAPIVersion)
		}
		return r, true, nil
	}
	return r, false, nil
}

func normalizeConsoleAPIVersion(raw string) string {
	value := strings.TrimSpace(strings.ToLower(raw))
	return strings.TrimPrefix(value, "v")
}
