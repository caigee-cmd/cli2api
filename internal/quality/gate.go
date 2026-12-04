package quality

import (
	"os"
	"strconv"
	"strings"
)

// Thresholds are the SLO budgets a route sample is evaluated against. Zero
// values disable the corresponding check. Defaults target an interactive
// streaming UX; operators can override them through environment variables.
type Thresholds struct {
	// MaxTTFTMs is the P95 TTFT budget above which a route is degraded.
	MaxTTFTMs int
	// MaxTPOTMs is the per-token decode budget (documentation only; the gate
	// uses AvgTPS for throughput).
	MaxTPOTMs int
	// MinTPS is the floor for average output throughput; below it the route
	// is degraded.
	MinTPS float64
	// MaxErrorRate is the failure-ratio ceiling above which the gate trips.
	MaxErrorRate float64
	// MaxLossRate is the incompletion/delivery-loss ratio ceiling.
	MaxLossRate float64
	// MinSample is the minimum observed requests before the gate draws a
	// conclusion; smaller samples stay healthy rather than over-react.
	MinSample int
}

// DefaultThresholds returns the built-in budgets, adjusted by CLI2API_QUALITY_*
// environment variables when present and parseable.
func DefaultThresholds() Thresholds {
	return Thresholds{
		MaxTTFTMs:    envInt("CLI2API_QUALITY_MAX_TTFT_MS", 8000),
		MaxTPOTMs:    envInt("CLI2API_QUALITY_MAX_TPOT_MS", 100),
		MinTPS:       envFloat("CLI2API_QUALITY_MIN_TPS", 4.0),
		MaxErrorRate: envRatio("CLI2API_QUALITY_MAX_ERROR_RATE", 0.10),
		MaxLossRate:  envRatio("CLI2API_QUALITY_MAX_LOSS_RATE", 0.05),
		MinSample:    envInt("CLI2API_QUALITY_MIN_SAMPLE", 20),
	}
}

// State is the gate verdict for a sampled route.
type State string

const (
	StateHealthy  State = "healthy"
	StateDegraded State = "degraded"
	StateTripped  State = "tripped"
)

// Report is the outcome of a gate evaluation: state plus human-readable
// reasons. Reasons are stable strings suitable for logs and tests.
type Report struct {
	State   State
	Reasons []string
}

// Evaluate compares a Snapshot against thresholds. It is pure: it performs no
// I/O and changes no state. Breaker/cooldown policy remains the executor's
// responsibility; this function only produces a verdict the routing layer may
// act on.
func Evaluate(snap Snapshot, th Thresholds) Report {
	if snap.Requests < th.MinSample {
		return Report{State: StateHealthy, Reasons: []string{"insufficient sample"}}
	}
	reasons := []string{}

	if snap.LossRate > th.MaxLossRate {
		reasons = append(reasons, "loss rate above budget")
	}
	if snap.ErrorRate > th.MaxErrorRate {
		reasons = append(reasons, "error rate above budget")
	}
	if len(reasons) > 0 {
		return Report{State: StateTripped, Reasons: reasons}
	}

	degraded := false
	if th.MaxTTFTMs > 0 && snap.TTFTP95 != nil && *snap.TTFTP95 > th.MaxTTFTMs {
		reasons = append(reasons, "ttft p95 above budget")
		degraded = true
	}
	if th.MinTPS > 0 && snap.AvgTPS < th.MinTPS {
		reasons = append(reasons, "output throughput below floor")
		degraded = true
	}
	if degraded {
		return Report{State: StateDegraded, Reasons: reasons}
	}
	return Report{State: StateHealthy, Reasons: []string{"within budget"}}
}

func envInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func envFloat(key string, fallback float64) float64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func envRatio(key string, fallback float64) float64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || value < 0 {
		return fallback
	}
	return value
}
