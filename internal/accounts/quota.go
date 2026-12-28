package accounts

// QuotaWindow is one provider-native usage period, such as Devin daily
// and weekly included quota. The top-level QuotaSnapshot fields stay the
// tighter of these windows for routing.
type QuotaWindow struct {
	ID         string  `json:"id"`
	Label      string  `json:"label,omitempty"`
	Used       float64 `json:"used"`
	Total      float64 `json:"total"`
	Remaining  float64 `json:"remaining"`
	Percentage float64 `json:"percentage"`
	Unit       string  `json:"unit,omitempty"`
	ResetAt    string  `json:"reset_at,omitempty"`
	Exceeded   bool    `json:"exceeded,omitempty"`
}

// QuotaPackageScopeAccountFEFO marks credit packages that the provider has
// confirmed are spendable by this account and carry a real package expiry. An
// empty or unknown scope never participates in FEFO ranking.
const QuotaPackageScopeAccountFEFO = "account-fefo"

// QuotaPackage is one upstream credit/resource pack that carries its own
// expiry. EndsAt is a Unix second; EndTime is the provider-native wall-clock
// string for display.
type QuotaPackage struct {
	Remain  float64 `json:"remain"`
	Used    float64 `json:"used"`
	Size    float64 `json:"size"`
	Unit    string  `json:"unit,omitempty"`
	Scope   string  `json:"scope,omitempty"`
	EndsAt  int64   `json:"ends_at,omitempty"`
	EndTime string  `json:"end_time,omitempty"`
}

// QuotaSnapshot is the quota state for one account.
// A zero value means "unknown". Exceeded gates quota routing; explicitly
// scoped package expiry may additionally guide opt-in FEFO scheduling.
type QuotaSnapshot struct {
	PeriodEndDate       string        `json:"period_end_date,omitempty"`
	ExpiringSoonCredits *float64      `json:"expiring_soon_credits,omitempty"`
	Used                float64       `json:"used"`
	Total               float64       `json:"total"`
	Remaining           float64       `json:"remaining"`
	Percentage          float64       `json:"percentage"`
	Unit                string        `json:"unit"`
	Exceeded            bool          `json:"exceeded"`
	Windows             []QuotaWindow `json:"windows,omitempty"`
	// ExpiresAt is the soonest package expiry (Unix seconds); 0 means the
	// provider did not report one. ExpiringRemain is the remaining amount that
	// expires at that time.
	ExpiresAt                int64          `json:"expires_at,omitempty"`
	ExpiringRemain           float64        `json:"expiring_remain,omitempty"`
	Packages                 []QuotaPackage `json:"packages,omitempty"`
	HasAddOn                 bool           `json:"has_add_on"`
	AddOnUsed                float64        `json:"add_on_used"`
	AddOnTotal               float64        `json:"add_on_total"`
	AddOnRemaining           float64        `json:"add_on_remaining"`
	AddOnUnit                string         `json:"add_on_unit"`
	AddOnAvailable           *bool          `json:"add_on_available,omitempty"`
	HasResourcePackage       bool           `json:"has_resource_package"`
	ResourcePackageUsed      float64        `json:"resource_package_used"`
	ResourcePackageTotal     float64        `json:"resource_package_total"`
	ResourcePackageRemaining float64        `json:"resource_package_remaining"`
	ResourcePackageUnit      string         `json:"resource_package_unit"`
	ResourcePackageAvailable *bool          `json:"resource_package_available,omitempty"`
	FetchedAt                string         `json:"fetched_at"`
	// Confidence and HasRemaining carry the provider's quota evidence into
	// routing. Unknown confidence must not participate in floor/exhaustion
	// blocking; HasRemaining distinguishes an explicit upstream zero balance
	// from an omitted remaining field.
	Confidence   string `json:"confidence,omitempty"`
	HasRemaining bool   `json:"has_remaining,omitempty"`
	// Plan is the upstream subscription tier. Empty means not reported.
	Plan string `json:"plan,omitempty"`
	// Overage fields are the upstream overage switch. Kiro fills them.
	// Status is ENABLED, DISABLED, or UNKNOWN. Empty means not reported.
	OverageStatus     string  `json:"overage_status,omitempty"`
	OverageCapability string  `json:"overage_capability,omitempty"`
	OverageCap        float64 `json:"overage_cap,omitempty"`
	OverageRate       float64 `json:"overage_rate,omitempty"`
	OverageCurrent    float64 `json:"overage_current,omitempty"`
}
