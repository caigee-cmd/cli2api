package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/adapters/custom"
	"github.com/caigee-cmd/cli2api/internal/control"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func (h *Handler) HandleProviders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET only")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": providers.List()})
}

func (h *Handler) HandleAccounts(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		items, err := h.Control.Accounts.List(r.Context(), r.URL.Query().Get("refresh") == "1")
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "account_list_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": items})
	case http.MethodPost:
		var input struct {
			Name                 string   `json:"name"`
			Provider             string   `json:"provider"`
			Region               string   `json:"region"`
			Enabled              bool     `json:"enabled"`
			MaxInFlight          int      `json:"max_inflight"`
			Priority             int      `json:"priority"`
			CreditFloor          *float64 `json:"credit_floor,omitempty"`
			PercentFloor         *float64 `json:"percent_floor,omitempty"`
			NoCooldown           *bool    `json:"no_cooldown"`
			AvailableStart       string   `json:"available_start"`
			AvailableEnd         string   `json:"available_end"`
			AvailableTimezone    string   `json:"available_timezone"`
			AvailableDays        string   `json:"available_days"`
			WorkBuddyAutoCheckin *bool    `json:"workbuddy_auto_checkin"`
			WorkBuddyCheckinTime string   `json:"workbuddy_checkin_time"`
			AutoCheckin          *bool    `json:"auto_checkin"`
			CheckinTime          string   `json:"checkin_time"`
			ProxyURL             string   `json:"proxy_url"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxConsoleBodyBytes)).Decode(&input); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		if _, _, err := providers.Resolve(input.Provider, input.Region); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_provider", err.Error())
			return
		}
		account, err := h.Control.Accounts.Create(r.Context(), accounts.CreateAccount{
			AutoCheckin: input.AutoCheckin, CheckinTime: input.CheckinTime,
			Name: input.Name, Provider: input.Provider, Region: input.Region,
			Enabled: input.Enabled, MaxInFlight: input.MaxInFlight, Priority: input.Priority,
			CreditFloor:    input.CreditFloor,
			PercentFloor:   input.PercentFloor,
			NoCooldown:     input.NoCooldown,
			AvailableStart: input.AvailableStart, AvailableEnd: input.AvailableEnd,
			AvailableTimezone: input.AvailableTimezone, AvailableDays: input.AvailableDays,
			WorkBuddyAutoCheckin: input.WorkBuddyAutoCheckin,
			WorkBuddyCheckinTime: input.WorkBuddyCheckinTime, ProxyURL: input.ProxyURL,
		})
		if err != nil {
			writeErr(w, http.StatusBadRequest, "account_create_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, account)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET or POST only")
	}
}

func (h *Handler) HandleCheckinAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	var input struct {
		Force           bool  `json:"force"`
		IncludeDisabled *bool `json:"include_disabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxConsoleBodyBytes)).Decode(&input); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	includeDisabled := false
	if h.System != nil {
		includeDisabled = h.System.Current(r.Context()).CheckinDisabledAccounts
	}
	if input.IncludeDisabled != nil {
		includeDisabled = *input.IncludeDisabled
	}
	results, err := h.Control.Accounts.CheckinAll(r.Context(), input.Force, includeDisabled)
	if err != nil {
		writeOperationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": results})
}

func (h *Handler) HandleAccountImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	raw, err := readConsoleBody(w, r, maxConsoleBodyBytes)
	if err != nil {
		writeConsoleBodyError(w, err)
		return
	}
	var input control.AccountImportInput
	if err = json.Unmarshal(raw, &input); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	result, err := h.Control.Accounts.ImportAll(r.Context(), input, raw)
	if err != nil {
		writeOperationError(w, err)
		return
	}
	// Single-credential imports keep the historical account body so existing
	// clients (and the add-account wizard) do not need a shape change.
	if result.Succeeded == 1 && result.Failed == 0 && len(result.Data) == 1 {
		writeJSON(w, http.StatusCreated, result.Data[0])
		return
	}
	status := http.StatusCreated
	if result.Failed > 0 {
		status = http.StatusOK
	}
	writeJSON(w, status, result)
}

func (h *Handler) HandleAccountBundleExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET only")
		return
	}
	bundle, err := h.Control.Accounts.ExportBundle(r.Context())
	if err != nil {
		code := "account_export_failed"
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "credential_export_unavailable") || strings.Contains(err.Error(), "master keyring") {
			code = "credential_export_unavailable"
			status = http.StatusServiceUnavailable
		}
		writeErr(w, status, code, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeJSON(w, http.StatusOK, bundle)
}

func (h *Handler) HandleAccountBundleImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	raw, err := readConsoleBody(w, r, maxConsoleBodyBytes)
	if err != nil {
		writeConsoleBodyError(w, err)
		return
	}
	var bundle control.AccountBundle
	if err = json.Unmarshal(raw, &bundle); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	result, err := h.Control.Accounts.ImportBundle(r.Context(), bundle)
	if err != nil {
		writeOperationError(w, err)
		return
	}
	status := http.StatusCreated
	if result.Failed > 0 {
		status = http.StatusOK
	}
	writeJSON(w, status, result)
}

func (h *Handler) HandleAccountByID(w http.ResponseWriter, r *http.Request) {
	relative := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/accounts/"), "/")
	parts := strings.Split(relative, "/")
	if len(parts) == 0 || parts[0] == "" {
		writeErr(w, http.StatusNotFound, "account_not_found", "account id required")
		return
	}
	accountID := parts[0]

	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			account, err := h.Control.Accounts.Get(r.Context(), accountID)
			if err != nil {
				writeErr(w, http.StatusNotFound, "account_not_found", err.Error())
				return
			}
			writeJSON(w, http.StatusOK, account)
		case http.MethodPatch:
			var raw json.RawMessage
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxConsoleBodyBytes)).Decode(&raw); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
				return
			}
			var input struct {
				Name                 string   `json:"name"`
				Enabled              *bool    `json:"enabled"`
				MaxInFlight          *int     `json:"max_inflight"`
				Priority             *int     `json:"priority"`
				CreditFloor          *float64 `json:"credit_floor"`
				PercentFloor         *float64 `json:"percent_floor"`
				NoCooldown           *bool    `json:"no_cooldown"`
				AvailableStart       *string  `json:"available_start"`
				AvailableEnd         *string  `json:"available_end"`
				AvailableTimezone    *string  `json:"available_timezone"`
				AvailableDays        *string  `json:"available_days"`
				WorkBuddyAutoCheckin *bool    `json:"workbuddy_auto_checkin"`
				WorkBuddyCheckinTime *string  `json:"workbuddy_checkin_time"`
				AutoCheckin          *bool    `json:"auto_checkin"`
				CheckinTime          *string  `json:"checkin_time"`
				ProxyURL             *string  `json:"proxy_url"`
				EnabledModels        []string `json:"enabled_models"`
				SetModelRouting      bool     `json:"set_model_routing"`
			}
			if err := json.Unmarshal(raw, &input); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
				return
			}
			account, err := h.Control.Accounts.Update(r.Context(), accountID, accounts.UpdateAccount{
				AutoCheckin: input.AutoCheckin, CheckinTime: input.CheckinTime,
				Name: input.Name, Enabled: input.Enabled, MaxInFlight: input.MaxInFlight, Priority: input.Priority,
				CreditFloor:     input.CreditFloor,
				PercentFloor:    input.PercentFloor,
				SetCreditFloor:  hasJSONField(raw, "credit_floor"),
				SetPercentFloor: hasJSONField(raw, "percent_floor"),
				NoCooldown:      input.NoCooldown,
				AvailableStart:  input.AvailableStart, AvailableEnd: input.AvailableEnd,
				AvailableTimezone: input.AvailableTimezone, AvailableDays: input.AvailableDays,
				SetAvailableWindow: hasJSONField(raw, "available_start") || hasJSONField(raw, "available_end") ||
					hasJSONField(raw, "available_timezone") || hasJSONField(raw, "available_days"),
				WorkBuddyAutoCheckin: input.WorkBuddyAutoCheckin,
				WorkBuddyCheckinTime: input.WorkBuddyCheckinTime, ProxyURL: input.ProxyURL,
				EnabledModels: input.EnabledModels, SetModelRouting: input.SetModelRouting,
			})
			if err != nil {
				writeErr(w, http.StatusBadRequest, "account_update_failed", err.Error())
				return
			}
			writeJSON(w, http.StatusOK, account)
		case http.MethodDelete:
			if err := h.Control.Accounts.Delete(r.Context(), accountID); err != nil {
				writeErr(w, http.StatusBadRequest, "account_delete_failed", err.Error())
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET, PATCH or DELETE only")
		}
		return
	}

	action := strings.Join(parts[1:], "/")
	if action == "usage-query" {
		h.handleCustomUsageQuery(w, r, accountID)
		return
	}
	if action == "refresh" {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
			return
		}
		if _, err := h.Control.Accounts.GetStored(r.Context(), accountID); err != nil {
			writeErr(w, http.StatusNotFound, "account_not_found", err.Error())
			return
		}
		if err := h.Control.Accounts.RefreshAccount(r.Context(), accountID, r.URL.Query().Get("quota") == "1"); err != nil {
			writeErr(w, http.StatusBadGateway, "account_refresh_failed", err.Error())
			return
		}
		view, err := h.Control.Accounts.Get(r.Context(), accountID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "account_view_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, view)
		return
	}
	if action == "overage" {
		h.handleAccountOverage(w, r, accountID)
		return
	}
	if action == "clear-cooldown" {
		h.handleAccountClearCooldown(w, r, accountID)
		return
	}
	required := map[string]string{
		"checkins":       http.MethodGet,
		"checkin":        http.MethodPost,
		"student-credit": http.MethodPost,
		"login/device":   http.MethodPost,
		"login/status":   http.MethodGet,
		"login/callback": http.MethodPost,
		"login/pat":      http.MethodPost,
		"rewarm":         http.MethodPost,
	}
	if want, ok := required[action]; ok && r.Method != want {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", want+" only")
		return
	}
	if action == "student-credit" {
		result, err := h.Control.Accounts.ClaimStudentCredit(r.Context(), accountID)
		if err != nil {
			writeOperationError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	if action == "export" {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET only")
			return
		}
		exported, err := h.Control.Accounts.Export(r.Context(), accountID)
		if err != nil {
			if strings.Contains(err.Error(), "credential_export_unavailable") || strings.Contains(err.Error(), "master keyring") {
				writeErr(w, http.StatusServiceUnavailable, "credential_export_unavailable", err.Error())
				return
			}
			writeErr(w, http.StatusNotFound, "credential_not_found", err.Error())
			return
		}
		payload := map[string]any{"format": exported.Format, "name": exported.Name}
		payload["encrypted"] = true
		if exported.Format == "qoder-native-v1" {
			payload["provider"] = exported.Provider
			payload["region"] = exported.Region
			payload["user_blob"] = exported.UserBlob
			payload["machine_id"] = exported.MachineID
		} else {
			payload["credential"] = exported.Credential
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		writeJSON(w, http.StatusOK, payload)
		return
	}
	var callbackURL, loginMethod, loginStartURL string
	body, err := readConsoleBody(w, r, maxConsoleBodyBytes)
	if err != nil {
		writeConsoleBodyError(w, err)
		return
	}
	if action == "login/device" || action == "login/callback" {
		if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 {
			var input struct {
				CallbackURL string `json:"callback_url"`
				LoginMethod string `json:"login_method"`
				StartURL    string `json:"start_url"`
			}
			if err := json.Unmarshal(trimmed, &input); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
				return
			}
			callbackURL = input.CallbackURL
			loginMethod = input.LoginMethod
			loginStartURL = input.StartURL
		}
	}
	result, err := h.Control.Accounts.Admin(r.Context(), control.AccountAdminAction{
		AccountID: accountID, Action: action, Method: r.Method, ContentType: r.Header.Get("Content-Type"), Body: body, CallbackURL: callbackURL, LoginMethod: loginMethod, LoginStartURL: loginStartURL,
	})
	if err != nil {
		writeOperationError(w, err)
		return
	}
	switch result.Kind {
	case "checkins":
		records, err := h.Control.Accounts.ListCheckins(r.Context(), accountID, 20)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "checkin_list_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": records})
	case "checkin":
		updated, err := h.Control.Accounts.Checkin(r.Context(), accountID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "checkin_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, updated)
	case "login_start":
		writeJSON(w, http.StatusOK, map[string]any{"authUrl": result.Session.AuthURL, "status": result.LoginStatus})
	case "login_status":
		writeJSON(w, http.StatusOK, map[string]any{"login": map[string]any{"status": result.LoginStatus, "message": result.LoginMsg}})
	case "login_complete":
		writeJSON(w, http.StatusOK, map[string]any{"login": map[string]any{"status": result.LoginStatus, "message": result.LoginMsg}})
	case "worker":
		copyWorkerResponseHeaders(w.Header(), result.Worker.Header)
		w.WriteHeader(result.Worker.Status)
		_, _ = w.Write(result.Worker.Body)
	default:
		writeErr(w, http.StatusNotFound, "not_found", "unknown account action")
	}
}

// copyWorkerResponseHeaders forwards only safe response headers from a
// child-process worker admin reply. Hop-by-hop headers, Content-Length, Date
// and Set-Cookie are dropped so a worker cannot desync or inject console
// cookies through the authenticated console proxy.
func copyWorkerResponseHeaders(dst, src http.Header) {
	for key, values := range src {
		canonical := http.CanonicalHeaderKey(key)
		switch canonical {
		case "Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "Content-Length", "Set-Cookie", "Date":
			continue
		}
		if canonical != "Content-Type" && canonical != "Retry-After" && canonical != "Cache-Control" && !strings.HasPrefix(canonical, "X-") {
			continue
		}
		for _, value := range values {
			if strings.ContainsAny(value, "\r\n") {
				continue
			}
			dst.Add(canonical, value)
		}
	}
}

// handleAccountClearCooldown resets the account's live cooldown. The optional
// body {"model": "..."} limits the reset to one model; without it the
// account-wide cooldown and every model cooldown are cleared.
func (h *Handler) handleAccountClearCooldown(w http.ResponseWriter, r *http.Request, accountID string) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	var input struct {
		Model string `json:"model"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxConsoleBodyBytes)).Decode(&input); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if _, err := h.Control.Accounts.GetStored(r.Context(), accountID); err != nil {
		writeErr(w, http.StatusNotFound, "account_not_found", err.Error())
		return
	}
	view, err := h.Control.Accounts.ClearCooldown(r.Context(), accountID, strings.TrimSpace(input.Model))
	if err != nil {
		writeOperationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *Handler) handleAccountOverage(w http.ResponseWriter, r *http.Request, accountID string) {
	var enabled *bool
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		var input struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxConsoleBodyBytes)).Decode(&input); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		enabled = &input.Enabled
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET or POST only")
		return
	}
	view, err := h.Control.Accounts.SyncOverage(r.Context(), accountID, enabled)
	if err != nil {
		writeOverageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func writeOverageError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, accounts.ErrAccountNotFound):
		writeErr(w, http.StatusNotFound, "account_not_found", err.Error())
	case errors.Is(err, providers.ErrUnsupported):
		writeErr(w, http.StatusBadRequest, "provider_unsupported", "overages are only available for Kiro accounts")
	case errors.Is(err, providers.ErrOverageUnavailable):
		writeErr(w, http.StatusBadRequest, "overage_unavailable", err.Error())
	default:
		writeErr(w, http.StatusBadGateway, "overage_failed", err.Error())
	}
}

// hasJSONField reports whether a JSON object contains a key, including when
// its value is null. It lets floor overrides distinguish "inherit" (null or
// absent) from an explicit numeric value without changing PATCH semantics.
func hasJSONField(raw json.RawMessage, key string) bool {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return false
	}
	_, ok := obj[key]
	return ok
}

func (h *Handler) handleCustomUsageQuery(w http.ResponseWriter, r *http.Request, accountID string) {
	switch r.Method {
	case http.MethodGet:
		view, err := h.Control.Accounts.CustomUsageQuery(r.Context(), accountID)
		if err != nil {
			writeOperationError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	case http.MethodPut:
		var input custom.UsageQueryInput
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxConsoleBodyBytes)).Decode(&input); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		view, err := h.Control.Accounts.SaveCustomUsageQuery(r.Context(), accountID, input)
		if err != nil {
			var op *control.OperationError
			if errors.As(err, &op) {
				writeOperationError(w, err)
				return
			}
			writeErr(w, http.StatusBadRequest, "invalid_usage_query", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, view)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET or PUT only")
	}
}
