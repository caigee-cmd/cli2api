package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/endpoint"
)

func TestResolveConsoleAPIRequest(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/overview?x=1", nil)
	got, versioned, err := resolveConsoleAPIRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if !versioned || got.URL.Path != "/api/overview" || got.URL.Query().Get("x") != "1" {
		t.Fatalf("rewritten request = versioned:%v path:%q query:%q", versioned, got.URL.Path, got.URL.RawQuery)
	}
	if req.URL.Path != "/api/v1/overview" {
		t.Fatal("resolver mutated the original request")
	}

	legacy := httptest.NewRequest(http.MethodGet, "/api/accounts", nil)
	legacy.Header.Set(endpoint.ConsoleAPIVersionHeader, "v1")
	got, versioned, err = resolveConsoleAPIRequest(legacy)
	if err != nil || !versioned || got != legacy {
		t.Fatalf("legacy request = got:%p versioned:%v err:%v", got, versioned, err)
	}

	future := httptest.NewRequest(http.MethodGet, "/api/v2/accounts", nil)
	if _, versioned, err = resolveConsoleAPIRequest(future); err == nil || !versioned {
		t.Fatalf("future version = versioned:%v err:%v", versioned, err)
	}
}

func TestVersionedConsoleRouteAndResponseHeader(t *testing.T) {
	s := New(Server{})
	s.mux.HandleFunc("/api/version-probe", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/version-probe" || r.URL.Query().Get("ok") != "1" {
			t.Fatalf("rewritten path = %q query=%q", r.URL.Path, r.URL.RawQuery)
		}
		w.WriteHeader(http.StatusNoContent)
	})

	for _, path := range []string{"/api/v1/version-probe?ok=1", "/api/version-probe?ok=1"} {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("%s status = %d body=%s", path, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get(endpoint.ConsoleAPIVersionHeader); got != endpoint.ConsoleAPIVersion {
			t.Fatalf("%s version header = %q", path, got)
		}
	}

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v2/version-probe", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unsupported version status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(endpoint.ConsoleAPIVersionHeader); got != endpoint.ConsoleAPIVersion {
		t.Fatalf("unsupported version header = %q", got)
	}
}
