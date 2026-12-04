package control

import (
	"context"
	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/proxy"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// defaultQuotaRefreshMinutes mirrors the runtime default. Control only uses it
// to present the effective setting; runtime remains the enforcement point.
const defaultQuotaRefreshMinutes = 30

type System struct {
	Settings          *Settings
	Accounts          *Accounts
	Pool              *executor.Pool
	Executor          *executor.ChatExecutor
	CrossProviderPool *atomic.Bool
	Mu                *sync.Mutex
}
type SystemSettingsPatch struct {
	CrossProviderModelPool  *bool             `json:"cross_provider_model_pool"`
	CheckinDisabledAccounts *bool             `json:"checkin_disabled_accounts"`
	RoutingStrategy         *string           `json:"routing_strategy"`
	ProxyURL                *string           `json:"proxy_url"`
	WorkBuddyCheckinTime    *string           `json:"workbuddy_checkin_time"`
	CheckinTimes            map[string]string `json:"checkin_times"`
	MaintenanceProbeHours   *int              `json:"maintenance_probe_hours"`
	CredentialRefresh       *bool             `json:"maintenance_credential_refresh"`
	QuotaRefreshMinutes     *int              `json:"maintenance_quota_minutes"`
}
type SystemSettings struct {
	CrossProviderModelPool  bool                          `json:"cross_provider_model_pool"`
	CheckinDisabledAccounts bool                          `json:"checkin_disabled_accounts"`
	RoutingStrategy         string                        `json:"routing_strategy"`
	ProxyURL                string                        `json:"proxy_url"`
	WorkBuddyCheckinTime    string                        `json:"workbuddy_checkin_time"`
	CheckinTimes            map[string]string             `json:"checkin_times"`
	Timezone                string                        `json:"timezone"`
	SessionAffinity         executor.SessionAffinityStats `json:"session_affinity"`
	MaintenanceProbeHours   int                           `json:"maintenance_probe_hours"`
	CredentialRefresh       bool                          `json:"maintenance_credential_refresh"`
	QuotaRefreshMinutes     int                           `json:"maintenance_quota_minutes"`
}

func (h *System) Current(ctx context.Context) SystemSettings {
	var proxyURL string
	checkin := ""
	checkinDisabledAccounts := false
	if h.Settings != nil {
		proxyURL, _, _ = h.Settings.GetSecret(ctx, proxyURLSecret)
		checkin = h.Settings.WorkBuddyCheckinTimeDefault(ctx)
		value, ok, err := h.Settings.GetSecret(ctx, checkinDisabledAccountsSecret)
		if ok && err == nil {
			checkinDisabledAccounts, _ = parseSettingBool(value)
		}
	}
	settings := SystemSettings{
		CrossProviderModelPool:  h.CrossProviderPool.Load(),
		CheckinDisabledAccounts: checkinDisabledAccounts,
		ProxyURL:                proxy.Redact(proxyURL),
		WorkBuddyCheckinTime:    checkin,
		CheckinTimes:            map[string]string{},
		Timezone:                time.Now().Format("MST -07:00"),
		MaintenanceProbeHours:   accounts.DefaultMaintenanceProbeHours,
		CredentialRefresh:       true,
		QuotaRefreshMinutes:     defaultQuotaRefreshMinutes,
	}
	if h.Settings != nil {
		if raw, ok, err := h.Settings.GetSecret(ctx, accounts.MaintenanceProbeHoursSecret); err == nil && ok {
			if hours, parseErr := strconv.Atoi(strings.TrimSpace(raw)); parseErr == nil && hours >= 0 {
				settings.MaintenanceProbeHours = hours
			}
		}
		if raw, ok, err := h.Settings.GetSecret(ctx, accounts.MaintenanceCredentialRefreshSecret); err == nil && ok {
			if enabled, parseErr := strconv.ParseBool(strings.TrimSpace(raw)); parseErr == nil {
				settings.CredentialRefresh = enabled
			}
		}
		if raw, ok, err := h.Settings.GetSecret(ctx, accounts.MaintenanceQuotaMinutesSecret); err == nil && ok {
			if minutes, parseErr := strconv.Atoi(strings.TrimSpace(raw)); parseErr == nil && minutes >= 0 {
				settings.QuotaRefreshMinutes = minutes
			}
		}
	}
	for _, descriptor := range providers.List() {
		if descriptor.SupportsCheckin() && h.Settings != nil {
			settings.CheckinTimes[descriptor.ID], _ = accounts.CheckinTimeDefault(ctx, h.Settings, descriptor.ID)
		}
	}
	if h.Pool != nil {
		settings.RoutingStrategy = h.Pool.RoutingStrategy()
	}
	if h.Executor != nil && h.Executor.SessionAffinity != nil {
		settings.SessionAffinity = h.Executor.SessionAffinity.Stats()
	}
	return settings
}

func (h *System) Patch(ctx context.Context, input SystemSettingsPatch) error {
	if input.CrossProviderModelPool == nil && input.CheckinDisabledAccounts == nil && input.RoutingStrategy == nil && input.ProxyURL == nil && input.WorkBuddyCheckinTime == nil && len(input.CheckinTimes) == 0 && input.MaintenanceProbeHours == nil && input.CredentialRefresh == nil && input.QuotaRefreshMinutes == nil {
		return operationError("invalid_request", "a system setting is required")
	}
	var strategy string
	if input.RoutingStrategy != nil {
		rawStrategy := strings.ToLower(strings.TrimSpace(*input.RoutingStrategy))
		if rawStrategy != accounts.RoutingStrategyRoundRobin && rawStrategy != accounts.RoutingStrategyWeightedRoundRobin && rawStrategy != accounts.RoutingStrategyFillFirst && rawStrategy != accounts.RoutingStrategyFEFO && rawStrategy != accounts.RoutingStrategyLeastQuotaFirst && rawStrategy != accounts.RoutingStrategyMostQuotaFirst {
			return operationError("invalid_routing_strategy", "routing_strategy must be round-robin, weighted-round-robin, fill-first, fefo, least-quota-first, or most-quota-first")
		}
		strategy = accounts.NormalizeRoutingStrategy(rawStrategy)
	}
	var checkinTime string
	checkinTimes := make(map[string]string, len(input.CheckinTimes))
	for providerID, value := range input.CheckinTimes {
		descriptor, found := providers.Get(providerID)
		if !found || descriptor.ID != providerID || !descriptor.SupportsCheckin() {
			return operationError("provider_unsupported", "check-in is not available for this provider")
		}
		normalized, err := accounts.NormalizeCheckinTime(value)
		if err != nil {
			return operationError("invalid_checkin_time", err.Error())
		}
		checkinTimes[providerID] = normalized
	}
	if input.WorkBuddyCheckinTime != nil {
		normalized, err := accounts.NormalizeWorkBuddyCheckinTime(*input.WorkBuddyCheckinTime)
		if err != nil || strings.TrimSpace(*input.WorkBuddyCheckinTime) == "" {
			return operationError("invalid_workbuddy_checkin_time", "workbuddy_checkin_time must use HH:mm")
		}
		checkinTime = normalized
		if value, exists := checkinTimes["workbuddy"]; exists && value != checkinTime {
			return operationError("invalid_checkin_time", "conflicting WorkBuddy check-in times")
		}
		checkinTimes["workbuddy"] = checkinTime
	}

	if h.Mu != nil {
		h.Mu.Lock()
		defer h.Mu.Unlock()
	}
	if input.ProxyURL != nil {
		// Read the persisted value, resolve redacted re-submits, validate,
		// and compare inside the same critical section that saves and
		// reloads. Doing the read outside the lock would let two concurrent
		// PATCHes interleave: a request submitting the old value could
		// compute proxyChanged against a stale read and then skip the write
		// while switching the runtime back to the old proxy, leaving the
		// database and the running workers disagreeing.
		existing, _, err := h.Settings.GetSecret(ctx, proxyURLSecret)
		if err != nil {
			return operationError("system_settings_read_failed", err.Error())
		}
		proxyURL := proxy.Preserve(existing, *input.ProxyURL)
		if err := proxy.ValidateHTTPOnly(proxyURL); err != nil {
			return operationError("invalid_proxy_url", err.Error())
		}
		proxyChanged := proxyURL != strings.TrimSpace(existing)

		// Persist clears as an explicit empty value (not a delete) so the
		// next boot distinguishes "user cleared it" from "never set" and
		// does not re-apply the environment bootstrap. An unchanged value
		// skips the write, but we still call ReloadProxyURL: whether the
		// workers actually need restarting is the Manager's call, which
		// knows if a previous reload failed.
		if proxyChanged {
			if err := h.Settings.SetSecretOrEmpty(ctx, proxyURLSecret, proxyURL); err != nil {
				return operationError("system_settings_save_failed", err.Error())
			}
		}
		if err := h.Accounts.ReloadProxyURL(ctx, proxyURL); err != nil {
			return operationError("proxy_reload_failed", err.Error())
		}
	}
	if input.CrossProviderModelPool != nil {
		enabled := *input.CrossProviderModelPool
		value := "0"
		if enabled {
			value = "1"
		}
		if err := h.Settings.SetSecret(ctx, crossProviderModelPoolSecret, value); err != nil {
			return operationError("system_settings_save_failed", err.Error())
		}
		h.CrossProviderPool.Store(enabled)
	}
	if input.CheckinDisabledAccounts != nil {
		value := "0"
		if *input.CheckinDisabledAccounts {
			value = "1"
		}
		if err := h.Settings.SetSecret(ctx, checkinDisabledAccountsSecret, value); err != nil {
			return operationError("system_settings_save_failed", err.Error())
		}
	}
	if input.RoutingStrategy != nil {
		if err := h.Settings.SetSecret(ctx, routingStrategySecret, strategy); err != nil {
			return operationError("system_settings_save_failed", err.Error())
		}
		h.Pool.SetRoutingStrategy(strategy)
	}
	for providerID, value := range checkinTimes {
		if err := h.Settings.SetSecret(ctx, accounts.CheckinTimeSecret(providerID), value); err != nil {
			return operationError("system_settings_save_failed", err.Error())
		}
	}
	if input.MaintenanceProbeHours != nil {
		hours := *input.MaintenanceProbeHours
		// Upper bound keeps a typo from disabling liveness for months, while
		// zero stays meaningful: it turns the unified probe off.
		if hours < 0 || hours > 24*30 {
			return operationError("invalid_maintenance_probe_hours", "maintenance_probe_hours must be between 0 and 720")
		}
		if err := h.Settings.SetSecret(ctx, accounts.MaintenanceProbeHoursSecret, strconv.Itoa(hours)); err != nil {
			return operationError("system_settings_save_failed", err.Error())
		}
	}
	if input.CredentialRefresh != nil {
		value := "0"
		if *input.CredentialRefresh {
			value = "1"
		}
		if err := h.Settings.SetSecret(ctx, accounts.MaintenanceCredentialRefreshSecret, value); err != nil {
			return operationError("system_settings_save_failed", err.Error())
		}
	}
	if input.QuotaRefreshMinutes != nil {
		minutes := *input.QuotaRefreshMinutes
		if minutes < 0 || minutes > 24*60 {
			return operationError("invalid_maintenance_quota_minutes", "maintenance_quota_minutes must be between 0 and 1440")
		}
		if err := h.Settings.SetSecret(ctx, accounts.MaintenanceQuotaMinutesSecret, strconv.Itoa(minutes)); err != nil {
			return operationError("system_settings_save_failed", err.Error())
		}
	}
	return nil
}
