package console

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/buildinfo"
	"github.com/caigee-cmd/cli2api/internal/control"
	"github.com/caigee-cmd/cli2api/internal/endpoint"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// overviewAccount is the light /api/overview account row. The overview page
// shell uses /api/overview/summary; this projection keeps the accounts key
// populated for API compat without store List / credential / overage probes.
type overviewAccount struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Provider      string `json:"provider"`
	Enabled       bool   `json:"enabled"`
	MaxInFlight   int    `json:"max_inflight"`
	Ready         bool   `json:"ready"`
	Hot           bool   `json:"hot"`
	InFlight      int    `json:"in_flight"`
	DownUntil     string `json:"down_until,omitempty"`
	LastErrorKind string `json:"last_error_kind,omitempty"`
}

func (h *Handler) HandleOverview(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("refresh") == "1" {
		refreshCtx, refreshCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = h.Control.Accounts.RefreshAll(refreshCtx, true)
		refreshCancel()
	}

	// Same shape as summary for worker headcounts: thin SQL meta + one pool
	// snapshot. Do not rebuild full AccountViews (quota JSON / credentials /
	// overage probes) just to fill overview.accounts.
	metas := []accounts.LiveAccountMeta{}
	if h.Control != nil && h.Control.Accounts != nil {
		rows, err := h.Control.Accounts.ListLiveMeta(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "account_list_failed", err.Error())
			return
		}
		metas = rows
	}
	var slots map[string]executor.ConsoleSlot
	if h.Pool != nil {
		slots = h.Pool.ConsoleSlots()
	}
	accountViews := buildOverviewAccounts(metas, slots, time.Now())

	var counts struct {
		Ready, Hot, Cooling, InFlight int
	}
	if h.Pool != nil {
		snap := h.Pool.Counts()
		counts.Ready = snap.Ready
		counts.Hot = snap.Hot
		counts.Cooling = snap.Cooling
		counts.InFlight = snap.InFlight
	}

	rawModels, _ := h.fetchDisplayModels(false, "", control.CatalogModeMerge)
	models := h.decorateModels(r.Context(), h.filterModels(r, rawModels))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"time": time.Now().Format(time.RFC3339),
		"proxy": map[string]any{
			"ok": true, "service": "cli2api", "port": h.cfgPort(),
			"providers":                 providerIDs(),
			"cross_provider_model_pool": h.crossProviderPoolOn(),
			"version":                   buildinfo.Version, "commit": buildinfo.Commit,
			"chat_url": "/v1/chat/completions",
		},
		"worker": map[string]any{
			"ok": counts.Ready > 0, "hot": counts.Hot > 0,
			"ready_count": counts.Ready, "hot_count": counts.Hot,
			"account_count": len(accountViews), "cooling_count": counts.Cooling,
			"in_flight": counts.InFlight,
		},
		"routing": map[string]any{
			"strategy":         h.Pool.RoutingStrategy(),
			"session_affinity": h.Executor.SessionAffinity.Stats(),
		},
		"accounts": accountViews,
		"models":   models,
		"access": map[string]any{
			"openai_base_url": "/v1", "chat_completions": endpoint.ChatCompletionsPath,
			"messages": endpoint.MessagesPath, "responses": endpoint.ResponsesPath,
			"models": endpoint.ModelsPath, "health": endpoint.HealthPath,
			"hint": "Console APIs and /v1 require the API key stored in SQLite.",
		},
		"ui": map[string]any{
			"needs_api_key_for_chat":        h.cfgProxyAPIKey() != "",
			"proxy_api_key_required_for_v1": h.cfgProxyAPIKey() != "",
		},
	})
}

// buildOverviewAccounts joins thin store meta with one ConsoleSlots snapshot.
// Quota / proxy / enabled_models stay off this path; /api/accounts still owns
// the full AccountView.
func buildOverviewAccounts(metas []accounts.LiveAccountMeta, slots map[string]executor.ConsoleSlot, now time.Time) []overviewAccount {
	out := make([]overviewAccount, 0, len(metas))
	for _, meta := range metas {
		row := overviewAccount{
			ID:          meta.ID,
			Name:        strings.TrimSpace(meta.Name),
			Provider:    meta.Provider,
			Enabled:     meta.Enabled,
			MaxInFlight: accounts.DefaultMaxInFlightValue(meta.MaxInFlight),
		}
		if row.Name == "" {
			row.Name = meta.ID
		}
		if slot, ok := slots[meta.ID]; ok {
			row.Ready = slot.Ready == nil || *slot.Ready
			row.Hot = slot.Hot != nil && *slot.Hot
			row.InFlight = slot.InFlight
			row.LastErrorKind = strings.TrimSpace(slot.LastKind)
			if !slot.DownUntil.IsZero() && now.Before(slot.DownUntil) {
				row.DownUntil = slot.DownUntil.UTC().Format(time.RFC3339)
			}
		}
		out = append(out, row)
	}
	return out
}

func (h *Handler) HandleOverviewSummary(w http.ResponseWriter, r *http.Request) {
	// Summary powers the shell and sidebar: keep it off the full AccountView
	// path (SQLite rows + credential probes for overage). Headcount is a COUNT;
	// ready/hot/cooling/in-flight come from the live pool under one lock.
	accountCount := 0
	if h.Control != nil && h.Control.Accounts != nil {
		if n, err := h.Control.Accounts.Count(r.Context()); err == nil {
			accountCount = n
		} else {
			writeErr(w, http.StatusInternalServerError, "account_list_failed", err.Error())
			return
		}
	}
	var counts struct {
		Ready, Hot, Cooling, InFlight int
	}
	if h.Pool != nil {
		snap := h.Pool.Counts()
		counts.Ready = snap.Ready
		counts.Hot = snap.Hot
		counts.Cooling = snap.Cooling
		counts.InFlight = snap.InFlight
	}
	modelCount := 0
	if h.Control != nil && h.Control.Catalog != nil {
		modelCount = h.Control.Catalog.CachedCount("", control.CatalogModeMerge)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"time": time.Now().Format(time.RFC3339),
		"proxy": map[string]any{
			"ok": true, "service": "cli2api", "port": h.cfgPort(),
			"providers":                 providerIDs(),
			"cross_provider_model_pool": h.crossProviderPoolOn(),
			"version":                   buildinfo.Version, "commit": buildinfo.Commit,
			"chat_url": "/v1/chat/completions",
		},
		"worker": map[string]any{
			"ok": counts.Ready > 0, "hot": counts.Hot > 0,
			"ready_count": counts.Ready, "hot_count": counts.Hot,
			"account_count": accountCount, "cooling_count": counts.Cooling,
			"in_flight": counts.InFlight,
		},
		"model_count": modelCount,
		"routing": map[string]any{
			"strategy":         h.Pool.RoutingStrategy(),
			"session_affinity": h.Executor.SessionAffinity.Stats(),
		},
		"access": map[string]any{
			"openai_base_url": "/v1", "chat_completions": endpoint.ChatCompletionsPath,
			"messages": endpoint.MessagesPath, "responses": endpoint.ResponsesPath,
			"models": endpoint.ModelsPath, "health": endpoint.HealthPath,
		},
	})
}

func providerIDs() []string {
	out := make([]string, 0, len(providers.List()))
	for _, d := range providers.List() {
		out = append(out, d.ID)
	}
	return out
}
