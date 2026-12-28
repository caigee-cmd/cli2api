package control

import (
	"context"
	"fmt"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/proxy"
)

const (
	crossProviderModelPoolSecret      = "cross_provider_model_pool"
	routingStrategySecret             = "routing_strategy"
	aggregationStrategyOverrideSecret = "aggregation_strategy_override"
	proxyURLSecret                    = "proxy_url"
	reliabilitySettingsSecret         = "reliability_settings"
	checkinDisabledAccountsSecret     = accounts.CheckinDisabledAccountsSecret
)

func EnsureProxyURL(ctx context.Context, store SecretStore, bootstrap string) (string, error) {
	value, ok, err := store.GetSecret(ctx, proxyURLSecret)
	if err != nil {
		return "", err
	}
	if !ok {
		value = strings.TrimSpace(bootstrap)
		if value != "" {
			if err := proxy.ValidateHTTPOnly(value); err != nil {
				return "", fmt.Errorf("invalid %s setting: %w", proxyURLSecret, err)
			}
		}
		if value != "" {
			if err := store.SetSecret(ctx, proxyURLSecret, value); err != nil {
				return "", fmt.Errorf("initialize system settings: %w", err)
			}
		}
	}
	if err := proxy.ValidateHTTPOnly(value); err != nil {
		return "", fmt.Errorf("invalid %s setting: %w", proxyURLSecret, err)
	}
	return strings.TrimSpace(value), nil
}

func EnsureCrossProviderModelPool(ctx context.Context, store SecretStore) (bool, error) {
	value, ok, err := store.GetSecret(ctx, crossProviderModelPoolSecret)
	if err != nil {
		return false, err
	}
	if !ok || strings.TrimSpace(value) == "" {
		if err := store.SetSecret(ctx, crossProviderModelPoolSecret, "1"); err != nil {
			return false, fmt.Errorf("initialize system settings: %w", err)
		}
		return true, nil
	}

	enabled, err := parseSettingBool(value)
	if err != nil {
		return false, fmt.Errorf("invalid %s setting: %w", crossProviderModelPoolSecret, err)
	}
	return enabled, nil
}

func EnsureRoutingStrategy(ctx context.Context, store SecretStore) (string, error) {
	value, ok, err := store.GetSecret(ctx, routingStrategySecret)
	if err != nil {
		return "", err
	}
	if !ok || strings.TrimSpace(value) == "" {
		value = accounts.RoutingStrategyWeightedRoundRobin
		if err := store.SetSecret(ctx, routingStrategySecret, value); err != nil {
			return "", fmt.Errorf("initialize routing strategy: %w", err)
		}
		return value, nil
	}
	canonical := accounts.MigrateRoutingStrategy(value)
	if canonical != strings.ToLower(strings.TrimSpace(value)) {
		if err := store.SetSecret(ctx, routingStrategySecret, canonical); err != nil {
			return "", fmt.Errorf("migrate routing strategy: %w", err)
		}
	}
	return canonical, nil
}

// EnsureAggregationStrategyOverride loads whether aggregate models may override
// the global routing strategy. Missing secrets default to off (global wins).
func EnsureAggregationStrategyOverride(ctx context.Context, store SecretStore) (bool, error) {
	value, ok, err := store.GetSecret(ctx, aggregationStrategyOverrideSecret)
	if err != nil {
		return false, err
	}
	if !ok || strings.TrimSpace(value) == "" {
		if err := store.SetSecret(ctx, aggregationStrategyOverrideSecret, "0"); err != nil {
			return false, fmt.Errorf("initialize aggregation strategy override: %w", err)
		}
		return false, nil
	}
	enabled, err := parseSettingBool(value)
	if err != nil {
		return false, fmt.Errorf("invalid %s setting: %w", aggregationStrategyOverrideSecret, err)
	}
	return enabled, nil
}

func EnsureWorkBuddyCheckinTime(ctx context.Context, store SecretStore) (string, error) {
	value, ok, err := store.GetSecret(ctx, accounts.WorkBuddyCheckinTimeSecret)
	if err != nil {
		return "", err
	}
	if !ok || strings.TrimSpace(value) == "" {
		value = accounts.DefaultWorkBuddyCheckinTime
		if err := store.SetSecret(ctx, accounts.WorkBuddyCheckinTimeSecret, value); err != nil {
			return "", fmt.Errorf("initialize workbuddy check-in time: %w", err)
		}
	}
	normalized, err := accounts.NormalizeWorkBuddyCheckinTime(value)
	if err != nil {
		return "", fmt.Errorf("invalid %s setting: %w", accounts.WorkBuddyCheckinTimeSecret, err)
	}
	if normalized != value {
		if err := store.SetSecret(ctx, accounts.WorkBuddyCheckinTimeSecret, normalized); err != nil {
			return "", fmt.Errorf("initialize workbuddy check-in time: %w", err)
		}
	}
	return normalized, nil
}

func EnsureCheckinDisabledAccounts(ctx context.Context, store SecretStore) (bool, error) {
	value, ok, err := store.GetSecret(ctx, checkinDisabledAccountsSecret)
	if err != nil {
		return false, err
	}
	if !ok || strings.TrimSpace(value) == "" {
		if err := store.SetSecret(ctx, checkinDisabledAccountsSecret, "0"); err != nil {
			return false, fmt.Errorf("initialize check-in settings: %w", err)
		}
		return false, nil
	}

	enabled, err := parseSettingBool(value)
	if err != nil {
		return false, fmt.Errorf("invalid %s setting: %w", checkinDisabledAccountsSecret, err)
	}
	return enabled, nil
}

// EnsureReliabilitySettings loads the operator reliability envelope. Missing
// secrets seed PersonalReliabilitySettings so boot and console share one default.
func EnsureReliabilitySettings(ctx context.Context, store SecretStore) (executor.ReliabilitySettings, error) {
	value, ok, err := store.GetSecret(ctx, reliabilitySettingsSecret)
	if err != nil {
		return executor.ReliabilitySettings{}, err
	}
	if !ok || strings.TrimSpace(value) == "" {
		settings := executor.PersonalReliabilitySettings()
		encoded, err := executor.EncodeReliabilitySettings(settings)
		if err != nil {
			return executor.ReliabilitySettings{}, fmt.Errorf("initialize reliability settings: %w", err)
		}
		if err := store.SetSecret(ctx, reliabilitySettingsSecret, encoded); err != nil {
			return executor.ReliabilitySettings{}, fmt.Errorf("initialize reliability settings: %w", err)
		}
		return settings, nil
	}
	settings, err := executor.DecodeReliabilitySettings(value)
	if err != nil {
		return executor.ReliabilitySettings{}, fmt.Errorf("invalid %s setting: %w", reliabilitySettingsSecret, err)
	}
	return settings, nil
}

func parseSettingBool(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "on", "yes":
		return true, nil
	case "0", "false", "off", "no":
		return false, nil
	default:
		return false, fmt.Errorf("expected 0 or 1, got %q", value)
	}
}
