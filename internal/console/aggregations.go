package console

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

type aggregationMemberInput struct {
	Provider  string `json:"provider"`
	Region    string `json:"region"`
	Model     string `json:"model"`
	AccountID string `json:"account_id"`
	Priority  int    `json:"priority"`
	Weight    int    `json:"weight"`
}

func decodeAggregationMembers(input []aggregationMemberInput) []accounts.AggregationMember {
	members := make([]accounts.AggregationMember, 0, len(input))
	for _, m := range input {
		members = append(members, accounts.AggregationMember{
			Provider: m.Provider, Region: m.Region, Model: m.Model, AccountID: m.AccountID,
			Priority: m.Priority, Weight: m.Weight,
		})
	}
	return members
}

func writeAggregationError(w http.ResponseWriter, err error, _ string) {
	if errors.Is(err, accounts.ErrAggregationNotFound) {
		writeErr(w, http.StatusNotFound, "aggregation_not_found", err.Error())
		return
	}
	// control wraps validation failures as OperationError("invalid_request"),
	// which writeOperationError already maps to 400.
	writeOperationError(w, err)
}

func (h *Handler) HandleAggregationPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	var input struct {
		ID       string          `json:"id"`
		Strategy string          `json:"strategy"`
		Document json.RawMessage `json:"document"`
		Message  string          `json:"message"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxConsoleBodyBytes)).Decode(&input); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	agg := accounts.Aggregation{
		ID: strings.TrimSpace(input.ID), Strategy: accounts.NormalizeAggregationStrategy(input.Strategy),
		Document: string(input.Document), Enabled: true, AllowFallbacks: true, MaxAttempts: 3,
	}
	if agg.ID == "" {
		agg.ID = "preview"
	}
	catalog := map[string]accounts.Aggregation{}
	if h.Control != nil && h.Control.Aggregations != nil {
		loaded, err := h.Control.Aggregations.Catalog(r.Context())
		if err != nil {
			writeAggregationError(w, err, "preview")
			return
		}
		catalog = loaded
	}
	var plan *executor.AggregatePlan
	var path string
	var err error
	if h.Executor != nil {
		plan, path, err = h.Executor.CompileAggregationPreview(r.Context(), agg, catalog, input.Message)
	} else {
		plan, path, err = executor.CompileAggregatePreview(agg, catalog, input.Message, nil)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	attempts := make([]executor.AggregatePreviewCandidate, 0, 1)
	if candidate, ok := h.Pool.PreviewAggregate(plan, executor.RouteQuery{PublicModel: plan.ID}); ok {
		attempts = append(attempts, candidate)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":     path,
		"attempts": attempts,
	})
}

func (h *Handler) HandleAggregations(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		list, err := h.Control.Aggregations.List(r.Context())
		if err != nil {
			writeAggregationError(w, err, "list")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": list})
	case http.MethodPost:
		var input struct {
			ID               string                   `json:"id"`
			Name             string                   `json:"name"`
			Enabled          *bool                    `json:"enabled"`
			Strategy         string                   `json:"strategy"`
			AllowFallbacks   *bool                    `json:"allow_fallbacks"`
			MaxAttempts      int                      `json:"max_attempts"`
			ContextLength    int                      `json:"context_length"`
			MaxOutputTokens  int                      `json:"max_output_tokens"`
			ReasoningOptions []string                 `json:"reasoning_options"`
			ReasoningEffort  string                   `json:"reasoning_effort"`
			Document         json.RawMessage          `json:"document"`
			Members          []aggregationMemberInput `json:"members"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxConsoleBodyBytes)).Decode(&input); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		enabled := true
		if input.Enabled != nil {
			enabled = *input.Enabled
		}
		allowFallbacks := true
		if input.AllowFallbacks != nil {
			allowFallbacks = *input.AllowFallbacks
		}
		agg, err := h.Control.Aggregations.Create(r.Context(), accounts.CreateAggregation{
			ID:               input.ID,
			Name:             input.Name,
			Enabled:          enabled,
			Strategy:         accounts.AggregationStrategy(input.Strategy),
			AllowFallbacks:   allowFallbacks,
			MaxAttempts:      input.MaxAttempts,
			ContextLength:    input.ContextLength,
			MaxOutputTokens:  input.MaxOutputTokens,
			ReasoningOptions: input.ReasoningOptions,
			ReasoningEffort:  input.ReasoningEffort,
			Document:         string(input.Document),
			Members:          decodeAggregationMembers(input.Members),
		})
		if err != nil {
			writeAggregationError(w, err, "create")
			return
		}
		writeJSON(w, http.StatusCreated, agg)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET or POST only")
	}
}

func (h *Handler) HandleAggregationByID(w http.ResponseWriter, r *http.Request) {
	id, err := aggregationIDFromRequestPath(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", "invalid aggregation id path")
		return
	}
	if id == "" {
		writeErr(w, http.StatusNotFound, "aggregation_not_found", "aggregation id required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		agg, err := h.Control.Aggregations.Get(r.Context(), id)
		if err != nil {
			writeAggregationError(w, err, "get")
			return
		}
		writeJSON(w, http.StatusOK, agg)
	case http.MethodPatch:
		var input struct {
			Name             *string                   `json:"name"`
			Enabled          *bool                     `json:"enabled"`
			Strategy         *string                   `json:"strategy"`
			AllowFallbacks   *bool                     `json:"allow_fallbacks"`
			MaxAttempts      *int                      `json:"max_attempts"`
			ContextLength    *int                      `json:"context_length"`
			MaxOutputTokens  *int                      `json:"max_output_tokens"`
			ReasoningOptions *[]string                 `json:"reasoning_options"`
			ReasoningEffort  *string                   `json:"reasoning_effort"`
			Document         *json.RawMessage          `json:"document"`
			Members          *[]aggregationMemberInput `json:"members"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxConsoleBodyBytes)).Decode(&input); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		var strategy *accounts.AggregationStrategy
		if input.Strategy != nil {
			value := accounts.AggregationStrategy(*input.Strategy)
			strategy = &value
		}
		var members *[]accounts.AggregationMember
		if input.Members != nil {
			decoded := decodeAggregationMembers(*input.Members)
			members = &decoded
		}
		var document *string
		if input.Document != nil {
			value := string(*input.Document)
			document = &value
		}
		agg, err := h.Control.Aggregations.Update(r.Context(), id, accounts.UpdateAggregation{
			Name: input.Name, Enabled: input.Enabled, Strategy: strategy,
			AllowFallbacks: input.AllowFallbacks, MaxAttempts: input.MaxAttempts,
			ContextLength: input.ContextLength, MaxOutputTokens: input.MaxOutputTokens,
			ReasoningOptions: input.ReasoningOptions, ReasoningEffort: input.ReasoningEffort,
			Document: document, Members: members,
		})
		if err != nil {
			writeAggregationError(w, err, "update")
			return
		}
		writeJSON(w, http.StatusOK, agg)
	case http.MethodDelete:
		if err := h.Control.Aggregations.Delete(r.Context(), id); err != nil {
			writeAggregationError(w, err, "delete")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET, PATCH, or DELETE only")
	}
}

// aggregationIDFromRequestPath preserves encoded slashes in IDs. Historically,
// unencoded leading/trailing slashes around the path suffix were trimmed, so keep
// that convenience while requiring encodeURIComponent-style escaping when a
// stored ID itself begins or ends with '/'.
func aggregationIDFromRequestPath(r *http.Request) (string, error) {
	const prefix = "/api/aggregations/"
	if r == nil || r.URL == nil {
		return "", errors.New("aggregation request path is missing")
	}
	escapedPath := r.URL.EscapedPath()
	if !strings.HasPrefix(escapedPath, prefix) {
		return "", errors.New("aggregation request path has an invalid prefix")
	}
	rawID := strings.Trim(strings.TrimPrefix(escapedPath, prefix), "/")
	id, err := url.PathUnescape(rawID)
	if err != nil {
		return "", err
	}
	return id, nil
}
