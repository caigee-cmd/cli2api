package accounts

import (
	"fmt"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/proxy"
)

const (
	DefaultMaxInFlight = 4
	DefaultPriority    = 50
	// MaxAPIKeyInFlight is the largest concurrency cap a client key may store.
	// Zero means unlimited, matching keys created before the cap existed.
	MaxAPIKeyInFlight = 256
)

func DefaultMaxInFlightValue(value int) int {
	if value <= 0 {
		return DefaultMaxInFlight
	}
	return value
}

// NormalizeAPIKeyMaxInFlight clamps a client-key concurrency cap. Zero and
// negatives mean unlimited. Values above MaxAPIKeyInFlight are not guessed
// down; the caller must reject them.
func NormalizeAPIKeyMaxInFlight(value int) int {
	if value <= 0 {
		return 0
	}
	return value
}

func ValidateAPIKeyMaxInFlight(value int) error {
	if value < 0 || value > MaxAPIKeyInFlight {
		return fmt.Errorf("max_inflight must be an integer from 0 to %d", MaxAPIKeyInFlight)
	}
	return nil
}

func DefaultPriorityValue(value int) int {
	if value <= 0 {
		return DefaultPriority
	}
	return value
}

// DefaultDropSystemPrompt is the create-time default. Pass-through policy keeps
// caller system prompts unless the operator explicitly opts into stripping.
// WorkBuddy still injects a leading placeholder when the body has no system
// (upstream 11128); Command sends "" so /alpha/generate does not inject the
// CLI mega-prompt. An explicit value always wins.
func DefaultDropSystemPrompt(provider string, value *bool) bool {
	_ = provider
	if value != nil {
		return *value
	}
	return false
}

func DefaultWorkBuddyAutoCheckin(value *bool) bool {
	if value == nil {
		return false
	}
	return *value
}

func ValidateModelContextLength(contextLength int) error {
	if contextLength < 0 || contextLength > 4_000_000 || (contextLength > 0 && contextLength < 1024) {
		return fmt.Errorf("context_length must be 0 or between 1024 and 4000000")
	}
	return nil
}

// ResolveWorkBuddyCheckinTime inherits defaultTime when value is empty.
func ResolveWorkBuddyCheckinTime(value, defaultTime string) (string, error) {
	if strings.TrimSpace(value) == "" {
		if strings.TrimSpace(defaultTime) == "" {
			return DefaultWorkBuddyCheckinTime, nil
		}
		return defaultTime, nil
	}
	return NormalizeWorkBuddyCheckinTime(value)
}

// ValidateAccountProxy enforces the per-provider proxy boundary. Child-process
// providers (Qoder) can only forward every cloud request through an http(s)
// proxy, so SOCKS is rejected for them; in-process providers (WorkBuddy, Trae)
// may use any scheme Parse accepts.
func ValidateAccountProxy(providerID, region, raw string) error {
	descriptor, _, err := providers.Resolve(providerID, region)
	if err != nil {
		return err
	}
	if descriptor.Runtime == providers.RuntimeChildProcess {
		if err := proxy.ValidateHTTPOnly(raw); err != nil {
			return fmt.Errorf("qoder account proxy: %w", err)
		}
		return nil
	}
	_, err = proxy.Parse(raw)
	return err
}
