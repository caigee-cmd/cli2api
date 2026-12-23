package server

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/caigee-cmd/cli2api/internal/buildinfo"
	"github.com/caigee-cmd/cli2api/internal/endpoint"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func providerIDs() []string {
	out := make([]string, 0, len(providers.List()))
	for _, d := range providers.List() {
		out = append(out, d.ID)
	}
	return out
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                        true,
		"service":                   "cli2api",
		"providers":                 providerIDs(),
		"cross_provider_model_pool": s.crossProviderOn(),
		"phase":                     "stable",
		"chat_url":                  endpoint.ChatCompletionsPath,
		"time":                      time.Now().UTC().Format(time.RFC3339),
		"version":                   buildinfo.Version,
		"commit":                    buildinfo.Commit,
		"build_time":                buildinfo.BuildTime,
		"maintenance":               s.updater().Maintenance.Load(),
	})
}

// handleReady is the readiness probe: liveness (/health) only proves the
// process is alive, while readiness also requires a reachable SQLite store and
// reports false once graceful shutdown starts draining.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	base := map[string]any{
		"service":    "cli2api",
		"version":    buildinfo.Version,
		"commit":     buildinfo.Commit,
		"build_time": buildinfo.BuildTime,
		"time":       time.Now().UTC().Format(time.RFC3339),
	}
	if s.Draining() {
		base["ready"] = false
		base["reason"] = "draining"
		writeJSON(w, http.StatusServiceUnavailable, base)
		return
	}
	// Managed update flips Maintenance so /api and /v1 reject new work. The
	// host updater's startup health check is allowed to see ready=true through
	// UpdateProbe so it can commit or roll back, while business traffic stays
	// blocked until the update reaches a terminal state. SQLite/dependency
	// checks below still run for that probe.
	maintenance := s.updater().Maintenance.Load()
	if maintenance && !s.updater().UpdateProbe.Load() {
		base["ready"] = false
		base["reason"] = "maintenance"
		writeJSON(w, http.StatusServiceUnavailable, base)
		return
	}
	if s.Ready != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.Ready(ctx); err != nil {
			base["ready"] = false
			base["reason"] = "dependency_unavailable"
			// Detail goes to the process log: /ready is unauthenticated and the
			// raw error can carry absolute data paths or filesystem state.
			log.Printf("[ready] dependency check failed: %v", err)
			writeJSON(w, http.StatusServiceUnavailable, base)
			return
		}
	}
	base["ready"] = true
	base["maintenance"] = maintenance
	writeJSON(w, http.StatusOK, base)
}
