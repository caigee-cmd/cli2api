package server

import (
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/endpoint"
	"github.com/caigee-cmd/cli2api/internal/webui"
)

func (s *Server) routes() {
	s.mux.HandleFunc(endpoint.HealthPath, s.handleHealth)
	s.mux.HandleFunc(endpoint.ReadyPath, s.handleReady)
	s.mux.HandleFunc("/api/events", s.withConsoleKey(s.consoleHandler().HandleEvents))
	s.mux.HandleFunc("/api/overview", s.withConsoleKey(s.consoleHandler().HandleOverview))
	s.mux.HandleFunc("/api/overview/summary", s.withConsoleKey(s.consoleHandler().HandleOverviewSummary))
	s.mux.HandleFunc("/api/live", s.withConsoleKey(s.consoleHandler().HandleLive))
	s.mux.HandleFunc("/api/system/update", s.withConsoleKey(s.consoleHandler().HandleSystemUpdate))
	s.mux.HandleFunc("/api/system/update/prepare", s.withConsoleKey(s.consoleHandler().HandleSystemUpdatePrepare))
	s.mux.HandleFunc("/api/system/update/apply", s.withConsoleKey(s.consoleHandler().HandleSystemUpdateConfirm))
	s.mux.HandleFunc("/api/system/update/cancel", s.withConsoleKey(s.consoleHandler().HandleSystemUpdateCancel))
	s.mux.HandleFunc("/api/system/update/rollback", s.withConsoleKey(s.consoleHandler().HandleSystemUpdateRollback))
	s.mux.HandleFunc("/api/system/update/recover", s.withConsoleKey(s.consoleHandler().HandleSystemUpdateRecover))
	s.mux.HandleFunc("/api/system/update/source", s.withConsoleKey(s.consoleHandler().HandleSystemUpdateSource))
	s.mux.HandleFunc("/api/system/settings", s.withConsoleKey(s.consoleHandler().HandleSystemSettings))
	s.mux.HandleFunc("/api/system/resources", s.withConsoleKey(s.consoleHandler().HandleSystemResources))
	s.mux.HandleFunc("/api/system/console-key", s.withConsoleKey(s.consoleHandler().HandleConsoleKey))
	s.mux.HandleFunc("/api/keys", s.withConsoleKey(s.consoleHandler().HandleAPIKeys))
	s.mux.HandleFunc("/api/keys/reveal", s.withConsoleKey(s.consoleHandler().HandleAPIKeyReveal))
	s.mux.HandleFunc("/api/keys/", s.withConsoleKey(s.consoleHandler().HandleAPIKeyByID))
	s.mux.HandleFunc("/api/aggregations", s.withConsoleKey(s.consoleHandler().HandleAggregations))
	s.mux.HandleFunc("/api/aggregations/preview", s.withConsoleKey(s.consoleHandler().HandleAggregationPreview))
	s.mux.HandleFunc("/api/aggregations/", s.withConsoleKey(s.consoleHandler().HandleAggregationByID))
	s.mux.HandleFunc("/api/models", s.withConsoleKey(s.consoleHandler().HandleModelsAPI))
	s.mux.HandleFunc("/api/models/check", s.withConsoleKey(s.consoleHandler().HandleModelProbe))
	s.mux.HandleFunc("/api/models/coverage", s.withConsoleKey(s.consoleHandler().HandleCatalogCoverage))
	s.mux.HandleFunc("/api/model-catalog", s.withConsoleKey(s.consoleHandler().HandleCatalogStatus))
	s.mux.HandleFunc("/api/models/", s.withConsoleKey(s.consoleHandler().HandleModelSetting))
	s.mux.HandleFunc("/api/providers", s.withConsoleKey(s.consoleHandler().HandleProviders))
	s.mux.HandleFunc("/api/provider-settings", s.withConsoleKey(s.consoleHandler().HandleProviderSettings))
	s.mux.HandleFunc("/api/provider-settings/catalog", s.withConsoleKey(s.consoleHandler().HandleProviderCatalog))
	s.mux.HandleFunc("/api/accounts", s.withConsoleKey(s.consoleHandler().HandleAccounts))
	s.mux.HandleFunc("/api/accounts/import", s.withConsoleKey(s.consoleHandler().HandleAccountImport))
	s.mux.HandleFunc("/api/accounts/export", s.withConsoleKey(s.consoleHandler().HandleAccountBundleExport))
	s.mux.HandleFunc("/api/accounts/import/bundle", s.withConsoleKey(s.consoleHandler().HandleAccountBundleImport))
	s.mux.HandleFunc("/api/accounts/checkin-all", s.withConsoleKey(s.consoleHandler().HandleCheckinAll))
	s.mux.HandleFunc("/api/accounts/", s.withConsoleKey(s.consoleHandler().HandleAccountByID))
	s.mux.HandleFunc("/api/logs", s.withConsoleKey(s.consoleHandler().HandleLogs))
	s.mux.HandleFunc("/api/logs/", s.withConsoleKey(s.consoleHandler().HandleLogs))
	s.mux.HandleFunc("/api/usage", s.withConsoleKey(s.consoleHandler().HandleUsage))
	s.mux.HandleFunc("/api/usage/", s.withConsoleKey(s.consoleHandler().HandleUsage))
	s.mux.HandleFunc("/api/chat", s.withConsoleKey(s.consoleHandler().HandleChat))
	s.mux.HandleFunc(endpoint.ModelsPath, s.withAPIKey(s.gatewayHandler().HandleModels))
	s.mux.HandleFunc(endpoint.ChatCompletionsPath, s.withAPIKey(s.gatewayHandler().HandleChatCompletions))
	s.mux.HandleFunc(endpoint.MessagesPath, s.withAPIKey(s.gatewayHandler().HandleAnthropicMessages))
	s.mux.HandleFunc(endpoint.ResponsesPath, s.withAPIKey(s.gatewayHandler().HandleResponses))
	s.mux.HandleFunc(endpoint.EmbeddingsPath, s.withAPIKey(s.gatewayHandler().HandleEmbeddings))
	s.mux.HandleFunc(endpoint.GeminiModelsPath, s.withAPIKey(s.gatewayHandler().HandleGeminiModels))
	s.mux.HandleFunc(endpoint.GeminiModelsPath+"/", s.withAPIKey(s.handleGeminiRoute))
	// Any other /v1 path is a client bug, not a console navigation. Answer with
	// the same JSON error envelope the SDKs parse instead of the SPA 404 text,
	// which left callers with "404 page not found" and no error code.
	s.mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "unknown_endpoint", "Unsupported endpoint: "+r.URL.Path)
	})

	ui := withUISecurityHeaders(webui.Handler())
	s.mux.Handle("/assets/", ui)
	s.mux.Handle("/favicon.svg", ui)
	s.mux.Handle("/favicon-dark.svg", ui)
	s.mux.Handle("/apple-touch-icon.svg", ui)
	s.mux.Handle("/og-card.svg", ui)
	s.mux.Handle("/site.webmanifest", ui)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" &&
			!strings.HasPrefix(r.URL.Path, "/assets/") &&
			r.URL.Path != "/favicon.svg" &&
			r.URL.Path != "/favicon-dark.svg" &&
			r.URL.Path != "/apple-touch-icon.svg" &&
			r.URL.Path != "/og-card.svg" &&
			r.URL.Path != "/site.webmanifest" {
			switch {
			case r.URL.Path == "/login" || r.URL.Path == "/auth" || r.URL.Path == "/providers" || r.URL.Path == "/model-pool" || strings.HasPrefix(r.URL.Path, "/model-pool/") || r.URL.Path == "/access" || r.URL.Path == "/accounts" || r.URL.Path == "/checkins" || r.URL.Path == "/system" || r.URL.Path == "/logs" || r.URL.Path == "/keys" || r.URL.Path == "/usage":
			default:
				http.NotFound(w, r)
				return
			}
		}
		data, err := webui.IndexHTML()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		setUISecurityHeaders(w)
		// The SPA shell names the current hashed bundle, so it must be
		// revalidated on every navigation; the bundles it points at are
		// immutable.
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	})
}
