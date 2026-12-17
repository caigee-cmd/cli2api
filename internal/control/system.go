package control

import (
	"context"
	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/proxy"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type System struct {
	Settings          *Settings
	Accounts          *Accounts
	Pool              *executor.Pool
	Executor          *executor.ChatExecutor
	CrossProviderPool *atomic.Bool
	Mu                *sync.Mutex
}

type SystemSettingsPatch struct {
	CrossProviderModelPool      *bool                    `json:"cross_provider_model_pool"`
	CheckinDisabledAccounts     *bool                    `json:"checkin_disabled_accounts"`
	RoutingStrategy             *string                  `json:"routing_strategy"`
	AggregationStrategyOverride *bool                    `json:"aggregation_strategy_override"`
	ProxyURL                    *string                  `json:"proxy_url"`
	WorkBuddyCheckinTime        *string                  `json:"workbuddy_checkin_time"`
	CheckinTimes                map[string]string        `json:"checkin_times"`
	Reliability                 *ReliabilitySettingsView `json:"reliability"`
}

type SystemSettings struct {
	CrossProviderModelPool      bool                          `json:"cross_provider_model_pool"`
	CheckinDisabledAccounts     bool                          `json:"checkin_disabled_accounts"`
	RoutingStrategy             string                        `json:"routing_strategy"`
	AggregationStrategyOverride bool                          `json:"aggregation_strategy_override"`
	ProxyURL                    string                        `json:"proxy_url"`
	WorkBuddyCheckinTime        string                        `json:"workbuddy_checkin_time"`
	CheckinTimes                map[string]string             `json:"checkin_times"`
	Timezone                    string                        `json:"timezone"`
	SessionAffinity             executor.SessionAffinityStats `json:"session_affinity"`
	Reliability                 ReliabilitySettingsView       `json:"reliability"`
	RoutingHealth               executor.RoutingHealth        `json:"routing_health"`
}

// ReliabilitySettingsView is the console-facing reliability envelope.
// Circuit window is seconds (not Go duration nanos).
type ReliabilitySettingsView struct {
	Circuit          executor.CircuitPolicyView `json:"circuit"`
	Retry            executor.RetryPolicy       `json:"retry"`
	WallClockSeconds int                        `json:"wall_clock_seconds"`
}

func reliabilityView(settings executor.ReliabilitySettings) ReliabilitySettingsView {
	return ReliabilitySettingsView{
		Circuit: executor.CircuitPolicyView{
			Auth: settings.Circuit.Auth, Quota: settings.Circuit.Quota, NotReady: settings.Circuit.NotReady,
			RateLimit: settings.Circuit.RateLimit, Unavailable: settings.Circuit.Unavailable, Default: settings.Circuit.Default,
			WindowSeconds: int(settings.Circuit.Window / time.Second),
		},
		Retry:            settings.Retry,
		WallClockSeconds: settings.WallClockSeconds,
	}
}

func reliabilityFromView(view ReliabilitySettingsView) executor.ReliabilitySettings {
	window := time.Duration(view.Circuit.WindowSeconds) * time.Second
	if view.Circuit.WindowSeconds <= 0 {
		window = time.Minute
	}
	return executor.ReliabilitySettings{
		Circuit: executor.CircuitPolicy{
			Auth: view.Circuit.Auth, Quota: view.Circuit.Quota, NotReady: view.Circuit.NotReady,
			RateLimit: view.Circuit.RateLimit, Unavailable: view.Circuit.Unavailable, Default: view.Circuit.Default,
			Window: window,
		},
		Retry:            view.Retry,
		WallClockSeconds: view.WallClockSeconds,
	}
}

func (h *System) liveReliability() executor.ReliabilitySettings {
	if h.Executor != nil {
		health := h.Executor.RoutingHealth()
		return reliabilityFromView(ReliabilitySettingsView{
			Circuit:          health.CircuitPolicy,
			Retry:            health.RetryPolicy,
			WallClockSeconds: health.WallClockSec,
		})
	}
	return executor.PersonalReliabilitySettings()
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
		Reliability:             reliabilityView(h.liveReliability()),
	}
	for _, descriptor := range providers.List() {
		if descriptor.SupportsCheckin() && h.Settings != nil {
			settings.CheckinTimes[descriptor.ID], _ = accounts.CheckinTimeDefault(ctx, h.Settings, descriptor.ID)
		}
	}
	if h.Pool != nil {
		settings.RoutingStrategy = h.Pool.RoutingStrategy()
		settings.AggregationStrategyOverride = h.Pool.AggregationStrategyOverride()
	}
	if h.Executor != nil {
		if h.Executor.SessionAffinity != nil {
			settings.SessionAffinity = h.Executor.SessionAffinity.Stats()
		}
		settings.RoutingHealth = h.Executor.RoutingHealth()
	}
	return settings
}

func (h *System) Patch(ctx context.Context, input SystemSettingsPatch) error {
	if input.CrossProviderModelPool == nil && input.CheckinDisabledAccounts == nil && input.RoutingStrategy == nil && input.AggregationStrategyOverride == nil && input.ProxyURL == nil && input.WorkBuddyCheckinTime == nil && len(input.CheckinTimes) == 0 && input.Reliability == nil {
		return operationError("invalid_request", "a system setting is required")
	}
	var strategy string
	if input.RoutingStrategy != nil {
		canonical, ok := accounts.ParseRoutingStrategyInput(*input.RoutingStrategy)
		if !ok {
			return operationError("invalid_routing_strategy", "routing_strategy must be weighted-round-robin, fill-first, fefo, least-busy, or adaptive")
		}
		strategy = canonical
	}
	var reliability executor.ReliabilitySettings
	if input.Reliability != nil {
		normalized, err := executor.NormalizeReliabilitySettings(reliabilityFromView(*input.Reliability))
		if err != nil {
			return operationError("invalid_reliability_settings", err.Error())
		}
		reliability = normalized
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
	if input.AggregationStrategyOverride != nil {
		enabled := *input.AggregationStrategyOverride
		value := "0"
		if enabled {
			value = "1"
		}
		if err := h.Settings.SetSecret(ctx, aggregationStrategyOverrideSecret, value); err != nil {
			return operationError("system_settings_save_failed", err.Error())
		}
		if h.Pool != nil {
			h.Pool.SetAggregationStrategyOverride(enabled)
		}
	}
	if input.Reliability != nil {
		encoded, err := executor.EncodeReliabilitySettings(reliability)
		if err != nil {
			return operationError("invalid_reliability_settings", err.Error())
		}
		if err := h.Settings.SetSecret(ctx, reliabilitySettingsSecret, encoded); err != nil {
			return operationError("system_settings_save_failed", err.Error())
		}
		if h.Executor != nil {
			h.Executor.ApplyReliabilitySettings(reliability)
		} else if h.Pool != nil {
			h.Pool.SetCircuitPolicy(reliability.Circuit)
		}
	}
	for providerID, value := range checkinTimes {
		if err := h.Settings.SetSecret(ctx, accounts.CheckinTimeSecret(providerID), value); err != nil {
			return operationError("system_settings_save_failed", err.Error())
		}
	}
	return nil
}
