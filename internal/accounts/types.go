package accounts

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrAccountNotFound = errors.New("account not found")
var ErrSecretNotFound = errors.New("secret not found")
var ErrAPIKeyNotFound = errors.New("api key not found")
var ErrAggregationNotFound = errors.New("aggregation not found")

const (
	DefaultWorkBuddyCheckinTime = "09:00"
	WorkBuddyCheckinTimeSecret  = "workbuddy_checkin_time"
)

type Account struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	RemoteUID      string `json:"remote_uid,omitempty"`
	Provider       string `json:"provider"`
	ProviderRegion string `json:"region"`
	AuthType       string `json:"auth_type"`
	Enabled        bool   `json:"enabled"`
	MaxInFlight    int    `json:"max_inflight"`
	Priority       int    `json:"priority"`
	// CreditFloor is the per-account credit floor override. Nil means "not
	// set" and defers to the global CLI2API_CREDIT_FLOOR; a non-nil value
	// (including 0, which disables the floor for this account) overrides it.
	// No omitempty: an explicit 0 must survive API responses so a caller can
	// distinguish "disable this account's floor" from "inherit the global floor".
	CreditFloor *float64 `json:"credit_floor"`
	// PercentFloor is the per-account floor for percent-denominated quota.
	// Nil defers to the global CLI2API_PERCENT_FLOOR; a non-nil value (including
	// 0, which disables the percent floor for this account) overrides it.
	PercentFloor *float64 `json:"percent_floor"`
	// NoCooldown is pool mode: transient failures (rate limit, unavailable,
	// not ready, quota) do not take this account out of rotation. Auth
	// failures still cool down. Quota and floor filtering is unaffected.
	NoCooldown bool `json:"no_cooldown"`
	// AvailableStart / AvailableEnd are a daily HH:mm window. Both empty means
	// always available. Cross-midnight windows use start > end (e.g. 22:00–06:00).
	// The end minute is exclusive. AvailableTimezone is IANA (empty = process local).
	// AvailableDays is comma-separated Go weekdays 0–6 (empty = every day).
	AvailableStart    string `json:"available_start,omitempty"`
	AvailableEnd      string `json:"available_end,omitempty"`
	AvailableTimezone string `json:"available_timezone,omitempty"`
	AvailableDays     string `json:"available_days,omitempty"`
	// EnabledModels limits which catalog models this account may serve.
	// ModelsRestricted reports whether the operator saved a list; an empty
	// list then serves nothing, while an unset list serves the catalog.
	EnabledModels    []string `json:"enabled_models,omitempty"`
	ModelsRestricted bool     `json:"models_restricted,omitempty"`
	// WorkBuddyAutoCheckin opts into scheduled daily check-in (default off).
	WorkBuddyAutoCheckin bool `json:"workbuddy_auto_checkin"`
	// WorkBuddyCheckinTime is the process-local daily check-in time.
	WorkBuddyCheckinTime string `json:"workbuddy_checkin_time"`
	AutoCheckin          bool   `json:"auto_checkin"`
	CheckinTime          string `json:"checkin_time"`
	// ProxyURL is the effective egress after a provider policy overlay. An
	// empty stored value inherits the provider proxy. Callers of Get and List
	// see that effective value; it is not written back to the row.
	ProxyURL string `json:"-"`
	// StoredProxyURL is the account's own proxy column. Empty means inherit.
	// ApplyProviderPolicy does not change it, so the console can edit the
	// override without pinning the inherited provider proxy.
	StoredProxyURL string `json:"-"`
	// LastCheckin* are display-only WorkBuddy ops results.
	LastCheckinAt     string `json:"last_checkin_at,omitempty"`
	LastCheckinMsg    string `json:"last_checkin_msg,omitempty"`
	LastCheckinStatus string `json:"last_checkin_status,omitempty"`
	// LastCheckinSource is "local" for a real check-in attempt and "upstream"
	// for a status-only read. LastCheckinSyncedAt is when the upstream status
	// was last verified, independent of when the check-in happened.
	LastCheckinSource   string `json:"last_checkin_source,omitempty"`
	LastCheckinSyncedAt string `json:"last_checkin_synced_at,omitempty"`
	// CheckinAutoTime is the upstream daily window start + 1 hour, stored as
	// HH:MM in the provider timezone. Empty means use the provider fallback.
	CheckinAutoTime string         `json:"checkin_auto_time,omitempty"`
	Status          string         `json:"status"`
	LastError       string         `json:"last_error,omitempty"`
	LastErrorKind   string         `json:"last_error_kind,omitempty"`
	CooldownUntil   *time.Time     `json:"cooldown_until,omitempty"`
	Quota           *QuotaSnapshot `json:"-"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

type CheckinAllResult struct {
	AccountID string `json:"account_id"`
	Provider  string `json:"provider"`
	Region    string `json:"region"`
	Status    string `json:"status"`
	Message   string `json:"message,omitempty"`
}

// CheckinStatusUpdate persists a read-only upstream status observation and the
// time it was verified. CheckinAt is empty for status syncs: LastCheckinAt is
// reserved for a real local check-in attempt, so an upstream "already" result
// cannot fabricate a claim timestamp. AutoTime is the derived HH:MM slot.
type CheckinStatusUpdate struct {
	Status    string
	Message   string
	Source    string
	CheckinAt string
	AutoTime  string
	SyncedAt  time.Time
}

type CreateAccount struct {
	AutoCheckin          *bool
	CheckinTime          string
	Name                 string
	Provider             string
	Region               string
	Enabled              bool
	MaxInFlight          int
	Priority             int
	CreditFloor          *float64
	PercentFloor         *float64
	NoCooldown           *bool
	AvailableStart       string
	AvailableEnd         string
	AvailableTimezone    string
	AvailableDays        string
	WorkBuddyAutoCheckin *bool
	WorkBuddyCheckinTime string
	ProxyURL             string
	EnabledModels        []string
	SetModelRouting      bool
}

type UpdateAccount struct {
	AutoCheckin *bool
	CheckinTime *string
	Name        string
	Enabled     *bool
	MaxInFlight *int
	Priority    *int
	// CreditFloor overrides the global floor when non-nil. A nil pointer
	// leaves the stored value unchanged on PATCH; a non-nil value (including
	// 0, which disables the floor for this account) is stored as the override.
	CreditFloor  *float64
	PercentFloor *float64
	// SetCreditFloor/SetPercentFloor let a caller explicitly clear an override
	// (store NULL) while leaving PATCH fields absent untouched. Without these,
	// a JSON null would be indistinguishable from an omitted field in *float64.
	SetCreditFloor    bool
	SetPercentFloor   bool
	NoCooldown        *bool
	AvailableStart    *string
	AvailableEnd      *string
	AvailableTimezone *string
	AvailableDays     *string
	// SetAvailableWindow clears or replaces the schedule when true.
	// Without it, omitted JSON fields leave the stored window untouched.
	SetAvailableWindow   bool
	WorkBuddyAutoCheckin *bool
	WorkBuddyCheckinTime *string
	ProxyURL             *string
	// EnabledModels replaces the stored allowlist when SetModelRouting is
	// true. Nil means the account can serve its whole catalog.
	EnabledModels   []string
	SetModelRouting bool
}

type NativeCredential struct {
	UserBlob  []byte `json:"-"`
	MachineID string `json:"machine_id"`
}

type ImportAccount struct {
	AutoCheckin          *bool
	CheckinTime          string
	Name                 string
	Provider             string
	Region               string
	Enabled              bool
	MaxInFlight          int
	Priority             int
	CreditFloor          *float64
	PercentFloor         *float64
	NoCooldown           *bool
	AvailableStart       string
	AvailableEnd         string
	AvailableTimezone    string
	AvailableDays        string
	WorkBuddyAutoCheckin *bool
	WorkBuddyCheckinTime string
	ProxyURL             string
	Credential           NativeCredential
}

// LiveAccountMeta is the store-side slice of /api/live: identity and capacity
// without quota JSON, credentials, or routing tables.
type LiveAccountMeta struct {
	ID          string
	Name        string
	Provider    string
	Enabled     bool
	MaxInFlight int
}

type AccountView struct {
	Account
	Ready    bool `json:"ready"`
	Hot      bool `json:"hot"`
	InFlight int  `json:"in_flight"`
	// InFlightSince is RFC3339 when the pool slot went busy (0→1); empty when idle.
	InFlightSince       string `json:"in_flight_since,omitempty"`
	Restarts            int    `json:"restarts"`
	RuntimeState        string `json:"runtime_state,omitempty"`
	NextRestartAt       string `json:"next_restart_at,omitempty"`
	RestartBackoffLevel int    `json:"restart_backoff_level,omitempty"`
	DownUntil           string `json:"down_until,omitempty"`
	// UpstreamDownUntil / GatewayDownUntil are the split account-wide clocks.
	// DownUntil remains the later of the two for callers that only need "is cooling".
	UpstreamDownUntil string            `json:"upstream_down_until,omitempty"`
	GatewayDownUntil  string            `json:"gateway_down_until,omitempty"`
	ModelCooldowns    map[string]string `json:"model_cooldowns,omitempty"`
	// ModelCooldownSources maps an active model id onto upstream|gateway.
	ModelCooldownSources map[string]string `json:"model_cooldown_sources,omitempty"`
	Quota                *QuotaSnapshot    `json:"quota,omitempty"`
	// QuotaSupported is false only when the provider adapter proves that no
	// quota endpoint exists. Nil means the capability is unknown, so the UI
	// must not turn missing data into a fake zero balance.
	QuotaSupported *bool `json:"quota_supported,omitempty"`
	// OverageWritable is set for Kiro. False means this login cannot name a
	// profile, so the console keeps the switch disabled. Nil means the
	// provider has no overage switch.
	OverageWritable *bool `json:"overage_writable,omitempty"`
	// ProxyURL is this account's saved override, redacted. Empty inherits.
	ProxyURL string `json:"proxy_url,omitempty"`
	// InheritedProxyURL is the provider proxy used when ProxyURL is empty,
	// redacted. Empty means the next fallback is the global proxy.
	InheritedProxyURL string `json:"inherited_proxy_url,omitempty"`
}

type ProviderModelSetting struct {
	MaxMode         bool
	ReasoningEffort string
}

// CheckinRecord is one persisted check-in claim attempt with its provider
// request id, verified reward/time and failure reason.
type CheckinRecord struct {
	ID                string    `json:"id"`
	AccountID         string    `json:"account_id"`
	Status            string    `json:"status"`
	Message           string    `json:"message"`
	CreatedAt         time.Time `json:"created_at"`
	ProviderRequestID string    `json:"provider_request_id,omitempty"`
	Reward            *float64  `json:"reward,omitempty"`
	VerifiedAt        string    `json:"verified_at,omitempty"`
	FailureReason     string    `json:"failure_reason,omitempty"`
}

// CheckinContractRecord is the write side for one claim attempt. The legacy
// RecordCheckin signature stays compatible by wrapping this with an empty
// contract.
type CheckinContractRecord struct {
	Status            string
	Message           string
	At                time.Time
	ProviderRequestID string
	Reward            *float64
	VerifiedAt        string
	FailureReason     string
	Source            string
	CanWriteClaimTime bool
}

// CooldownRow is one persisted cooldown: account-wide when Model is empty,
// scoped to a single canonical model otherwise. ModelKind holds the
// per-model previous failure kind (empty for the account-wide row) so the
// backoff ladder can resume after a restart without cross-model confusion.
// Source is upstream|gateway (see CooldownSource*).
type CooldownRow struct {
	AccountID    string
	Model        string
	Source       string
	DownUntil    time.Time
	BackoffLevel int
	Kind         string
	Message      string
	ModelKind    string
}

func NormalizeWorkBuddyCheckinTime(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return DefaultWorkBuddyCheckinTime, nil
	}
	parsed, err := time.Parse("15:04", value)
	if err != nil || parsed.Format("15:04") != value {
		return "", fmt.Errorf("workbuddy_checkin_time must use HH:mm")
	}
	return value, nil
}
