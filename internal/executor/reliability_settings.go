package executor

import (
	"encoding/json"
	"fmt"
	"time"
)

// ReliabilitySettings is the operator-tunable reliability envelope persisted
// as a single system secret and applied to Pool + ChatExecutor on boot/PATCH.
type ReliabilitySettings struct {
	Circuit          CircuitPolicy `json:"circuit"`
	Retry            RetryPolicy   `json:"retry"`
	WallClockSeconds int           `json:"wall_clock_seconds"`
}

// PersonalReliabilitySettings is the live-process default for personal pools.
func PersonalReliabilitySettings() ReliabilitySettings {
	return ReliabilitySettings{
		Circuit: PersonalCircuitPolicy(),
		Retry:   DefaultRetryPolicy(),
		// 0 → ChatExecutor derives 3× first-byte (2–5m).
		WallClockSeconds: 0,
	}
}

// NormalizeReliabilitySettings clamps and fills zeros sensibly.
func NormalizeReliabilitySettings(raw ReliabilitySettings) (ReliabilitySettings, error) {
	out := raw
	if out.Circuit.Window <= 0 {
		out.Circuit.Window = time.Minute
	}
	if out.Circuit.Window > 24*time.Hour {
		return ReliabilitySettings{}, fmt.Errorf("circuit window must be ≤ 24h")
	}
	for _, n := range []int{out.Circuit.Auth, out.Circuit.Quota, out.Circuit.NotReady, out.Circuit.RateLimit, out.Circuit.Unavailable, out.Circuit.Default} {
		if n < 0 || n > 32 {
			return ReliabilitySettings{}, fmt.Errorf("circuit allowed_fails must be 0–32")
		}
	}
	if out.Retry.Auth < 0 || out.Retry.Quota < 0 || out.Retry.Timeout < 0 ||
		out.Retry.Unavailable < 0 || out.Retry.RateLimit < 0 || out.Retry.Default < 0 {
		return ReliabilitySettings{}, fmt.Errorf("retry budgets must be ≥ 0")
	}
	if out.Retry.Timeout > maxExhaustiveAttempts || out.Retry.Unavailable > maxExhaustiveAttempts ||
		out.Retry.RateLimit > maxExhaustiveAttempts || out.Retry.Default > maxExhaustiveAttempts ||
		out.Retry.Auth > maxExhaustiveAttempts || out.Retry.Quota > maxExhaustiveAttempts {
		return ReliabilitySettings{}, fmt.Errorf("retry budgets must be ≤ %d", maxExhaustiveAttempts)
	}
	// Upgrade the old auto-seeded retry envelope. It capped timeouts/unavailable
	// errors before every eligible account had been considered, which could
	// terminate a request while a healthy later account still existed.
	if legacyDefaultRetryPolicy(out.Retry) {
		out.Retry = DefaultRetryPolicy()
	}
	// Zero retry budgets mean "use defaults" so partial PATCH JSON is safe.
	defaults := DefaultRetryPolicy()
	if out.Retry.RateLimit == 0 && out.Retry.Timeout == 0 && out.Retry.Unavailable == 0 &&
		out.Retry.Auth == 0 && out.Retry.Quota == 0 && out.Retry.Default == 0 {
		out.Retry = defaults
	} else {
		if out.Retry.RateLimit == 0 {
			out.Retry.RateLimit = defaults.RateLimit
		}
		if out.Retry.Timeout == 0 {
			out.Retry.Timeout = defaults.Timeout
		}
		if out.Retry.Unavailable == 0 {
			out.Retry.Unavailable = defaults.Unavailable
		}
		if out.Retry.Auth == 0 {
			out.Retry.Auth = defaults.Auth
		}
		if out.Retry.Quota == 0 {
			out.Retry.Quota = defaults.Quota
		}
		if out.Retry.Default == 0 {
			out.Retry.Default = defaults.Default
		}
	}
	if out.WallClockSeconds < 0 || out.WallClockSeconds > 3600 {
		return ReliabilitySettings{}, fmt.Errorf("wall_clock_seconds must be 0–3600")
	}
	return out, nil
}

func legacyDefaultRetryPolicy(p RetryPolicy) bool {
	return p == (RetryPolicy{
		RateLimit:   maxExhaustiveAttempts,
		Timeout:     4,
		Unavailable: 8,
		Auth:        2,
		Quota:       2,
		Default:     maxExhaustiveAttempts,
	})
}

func EncodeReliabilitySettings(s ReliabilitySettings) (string, error) {
	normalized, err := NormalizeReliabilitySettings(s)
	if err != nil {
		return "", err
	}
	// Persist Window as seconds for JSON clarity via a wire DTO.
	wire := reliabilitySettingsWire{
		Circuit: circuitPolicyWire{
			Auth: normalized.Circuit.Auth, Quota: normalized.Circuit.Quota,
			NotReady: normalized.Circuit.NotReady, RateLimit: normalized.Circuit.RateLimit,
			Unavailable: normalized.Circuit.Unavailable, Default: normalized.Circuit.Default,
			WindowSeconds: int(normalized.Circuit.Window / time.Second),
		},
		Retry:            normalized.Retry,
		WallClockSeconds: normalized.WallClockSeconds,
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func DecodeReliabilitySettings(raw string) (ReliabilitySettings, error) {
	raw = string([]byte(raw)) // copy
	if raw == "" || raw == "{}" {
		return PersonalReliabilitySettings(), nil
	}
	var wire reliabilitySettingsWire
	if err := json.Unmarshal([]byte(raw), &wire); err != nil {
		return ReliabilitySettings{}, fmt.Errorf("invalid reliability settings JSON: %w", err)
	}
	window := time.Duration(wire.Circuit.WindowSeconds) * time.Second
	if wire.Circuit.WindowSeconds <= 0 {
		window = time.Minute
	}
	return NormalizeReliabilitySettings(ReliabilitySettings{
		Circuit: CircuitPolicy{
			Auth: wire.Circuit.Auth, Quota: wire.Circuit.Quota, NotReady: wire.Circuit.NotReady,
			RateLimit: wire.Circuit.RateLimit, Unavailable: wire.Circuit.Unavailable,
			Default: wire.Circuit.Default, Window: window,
		},
		Retry:            wire.Retry,
		WallClockSeconds: wire.WallClockSeconds,
	})
}

type reliabilitySettingsWire struct {
	Circuit          circuitPolicyWire `json:"circuit"`
	Retry            RetryPolicy       `json:"retry"`
	WallClockSeconds int               `json:"wall_clock_seconds"`
}

type circuitPolicyWire struct {
	Auth          int `json:"auth"`
	Quota         int `json:"quota"`
	NotReady      int `json:"not_ready"`
	RateLimit     int `json:"rate_limit"`
	Unavailable   int `json:"unavailable"`
	Default       int `json:"default"`
	WindowSeconds int `json:"window_seconds"`
}

// RoutingHealth is a read-only console snapshot of live adaptive + circuit state.
type RoutingHealth struct {
	CircuitPolicy CircuitPolicyView    `json:"circuit_policy"`
	RetryPolicy   RetryPolicy          `json:"retry_policy"`
	WallClockSec  int                  `json:"wall_clock_seconds"`
	Adaptive      []AdaptiveSampleView `json:"adaptive"`
	Circuits      []CircuitCountView   `json:"circuits"`
}

type CircuitPolicyView struct {
	Auth          int `json:"auth"`
	Quota         int `json:"quota"`
	NotReady      int `json:"not_ready"`
	RateLimit     int `json:"rate_limit"`
	Unavailable   int `json:"unavailable"`
	Default       int `json:"default"`
	WindowSeconds int `json:"window_seconds"`
}

type AdaptiveSampleView struct {
	Key        string  `json:"key"`
	ErrorEMA   float64 `json:"error_ema"`
	LatencyEMA float64 `json:"latency_ema_ms"`
	Samples    int     `json:"samples"`
	UpdatedAt  string  `json:"updated_at,omitempty"`
}

type CircuitCountView struct {
	Key     string `json:"key"`
	Count   int    `json:"count"`
	ResetAt string `json:"reset_at,omitempty"`
}
