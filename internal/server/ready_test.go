package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appupdate "github.com/caigee-cmd/cli2api/internal/update"
)

func TestHealthPayloadHasStablePhase(t *testing.T) {
	s := New(Server{Ready: func(ctx context.Context) error { return nil }})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health = %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, `"ui-preview"`) {
		t.Fatalf("liveness must not advertise ui-preview: %s", body)
	}
	if !strings.Contains(body, `"phase":"stable"`) {
		t.Fatalf("expected phase=stable in %s", body)
	}
}

func TestReadyProbeChecksDependency(t *testing.T) {
	down := errors.New("sqlite down")
	s := New(Server{Ready: func(ctx context.Context) error { return down }})
	req := httptest.NewRequest(http.MethodGet, "/ready", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("ready with failed dependency = %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "dependency_unavailable") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestReadyProbeFlipsDuringDrainingWhileHealthStaysUp(t *testing.T) {
	s := New(Server{Ready: func(ctx context.Context) error { return nil }})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("ready = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	s.MarkDraining()

	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"draining"`) {
		t.Fatalf("draining ready = %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("liveness must stay 200 while draining, got %d", rec.Code)
	}
}

func TestReadyProbeFlipsDuringMaintenanceWhileHealthStaysUp(t *testing.T) {
	coord := &appupdate.Coordinator{}
	s := New(Server{
		Ready:  func(ctx context.Context) error { return nil },
		Update: coord,
	})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("ready = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	coord.Maintenance.Store(true)
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"maintenance"`) {
		t.Fatalf("maintenance ready = %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("liveness must stay 200 during maintenance, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"maintenance":true`) {
		t.Fatalf("health should advertise maintenance: %s", rec.Body.String())
	}
}

func TestReadyProbeAllowsUpdaterProbeWhileTrafficStaysBlocked(t *testing.T) {
	coord := &appupdate.Coordinator{}
	coord.Maintenance.Store(true)
	coord.UpdateProbe.Store(true)
	s := New(Server{
		Ready:  func(ctx context.Context) error { return nil },
		Update: coord,
	})

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ready":true`) || !strings.Contains(rec.Body.String(), `"maintenance":true`) {
		t.Fatalf("updater probe ready = %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"service_updating"`) {
		t.Fatalf("business route during updater probe = %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"maintenance":true`) {
		t.Fatalf("health during updater probe = %d %s", rec.Code, rec.Body.String())
	}
}

func TestMiddlewareEchoesOrGeneratesTraceID(t *testing.T) {
	s := New(Server{})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	req.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	s.Handler().ServeHTTP(rec, req)
	if got := rec.Header().Get("X-Trace-Id"); got != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("X-Trace-Id = %q", got)
	}

	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if got := rec.Header().Get("X-Trace-Id"); len(got) != 32 {
		t.Fatalf("generated X-Trace-Id = %q, want 32 hex chars", got)
	}
}

func TestServerErrorsCarryGatewaySourceHeader(t *testing.T) {
	rec := httptest.NewRecorder()
	writeErr(rec, http.StatusUnauthorized, "invalid_api_key", "missing")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("X-CLI2API-Error-Source"); got != "gateway" {
		t.Fatalf("error source = %q, want gateway", got)
	}
}
