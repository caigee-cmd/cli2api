package custom

import (
	"fmt"
	"math"
	"net/url"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

const defaultNewAPIQuotaPerUnit = 500000

func creditInfo(used, total, remaining float64, exceeded bool, now time.Time) *providers.QuotaInfo {
	used = finiteNonNegative(used)
	total = finiteNonNegative(total)
	remaining = finiteNonNegative(remaining)
	if total == 0 && (used > 0 || remaining > 0) {
		total = used + remaining
	}
	if remaining == 0 && total > used {
		remaining = total - used
	}
	percentage := 0.0
	if total > 0 {
		percentage = used / total * 100
		if percentage > 100 {
			percentage = 100
		}
	}
	if total > 0 && remaining <= 0 {
		exceeded = true
	}
	// A recognized zero balance is exhausted, not "not fetched yet". An empty
	// snapshot is dropped by the runtime and the card stays on the loading line.
	if used == 0 && total == 0 && remaining == 0 {
		exceeded = true
		percentage = 100
	}
	return &providers.QuotaInfo{
		Used: used, Total: total, Remaining: remaining,
		Percentage: percentage, Unit: "credits", Exceeded: exceeded,
		FetchedAt:  now.UTC().Format(time.RFC3339),
		ProviderID: ProviderID,
	}
}

func finiteNonNegative(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0
	}
	return value
}

func endpointOrigin(base string) (string, error) {
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("custom balance: invalid base url")
	}
	return parsed.Scheme + "://" + parsed.Host, nil
}
