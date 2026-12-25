// Package providerspec is the declarative Provider Spec (D13): data that
// describes a supplier. Built-in adapters embed YAML; custom endpoints store
// the same shape in SQLite. Hooks stay in code; Spec never invents outbound
// chat parameters (pass-through / ClientParams only).
package providerspec

import (
	"fmt"
	"strings"
)

// AuthType mirrors providers.AuthType without importing adapters.
type AuthType string

const (
	AuthNone   AuthType = "none"
	AuthOAuth  AuthType = "oauth"
	AuthPAT    AuthType = "pat"
	AuthNative AuthType = "native"
)

// RuntimeKind mirrors providers.RuntimeKind.
type RuntimeKind string

const (
	RuntimeInProcess    RuntimeKind = "in_process"
	RuntimeChildProcess RuntimeKind = "child_process"
)

// Dialect is the upstream wire format.
type Dialect string

const (
	DialectOpenAIChat Dialect = "openai_chat"
	DialectAnthropic  Dialect = "anthropic"
	DialectResponses  Dialect = "responses"
	DialectCOSY       Dialect = "cosy"
	DialectSolo       Dialect = "solo"
	DialectPrivate    Dialect = "private"
	DialectAuto       Dialect = "auto"
)

// CatalogSource is how the model list is obtained.
type CatalogSource string

const (
	CatalogAPI    CatalogSource = "api"
	CatalogStatic CatalogSource = "static"
	CatalogManual CatalogSource = "manual"
)

// QuotaProbe is how credits/usage are read.
type QuotaProbe string

const (
	QuotaAPI    QuotaProbe = "api"
	QuotaScript QuotaProbe = "script"
	QuotaNone   QuotaProbe = "none"
)

// TransformProfile selects a named policy profile (none/compat/strict).
type TransformProfile string

const (
	ProfileNone   TransformProfile = "none"
	ProfileCompat TransformProfile = "compat"
	ProfileStrict TransformProfile = "strict"
)

// Spec is one provider's declarative surface.
type Spec struct {
	ID      string      `yaml:"id" json:"id"`
	Label   string      `yaml:"label" json:"label"`
	Runtime RuntimeKind `yaml:"runtime" json:"runtime"`
	Auth    AuthBlock   `yaml:"auth" json:"auth"`
	// AuthTypes is the complete auth-type set when a provider supports more
	// than one login method (for example Qoder PAT + legacy OAuth). Auth stays
	// the primary/backward-compatible block for older custom specs.
	AuthTypes         []AuthType       `yaml:"auth_types,omitempty" json:"auth_types,omitempty"`
	Dialect           Dialect          `yaml:"dialect" json:"dialect"`
	NativeEntries     []string         `yaml:"native_entries" json:"native_entries,omitempty"`
	Capabilities      Capabilities     `yaml:"capabilities" json:"capabilities"`
	Regions           []Region         `yaml:"regions" json:"regions"`
	DefaultRegion     string           `yaml:"default_region" json:"default_region"`
	Catalog           CatalogBlock     `yaml:"catalog" json:"catalog"`
	TransformProfile  TransformProfile `yaml:"transform_profile" json:"transform_profile"`
	Quota             QuotaBlock       `yaml:"quota" json:"quota"`
	ErrorMap          string           `yaml:"error_map" json:"error_map"`
	CredentialFormats []string         `yaml:"credential_formats" json:"credential_formats"`
}

// EffectiveAuthTypes returns the declared auth set, falling back to the
// legacy single auth block for older custom specs.
func (s Spec) EffectiveAuthTypes() []AuthType {
	if len(s.AuthTypes) > 0 {
		return append([]AuthType(nil), s.AuthTypes...)
	}
	if s.Auth.Type != "" {
		return []AuthType{s.Auth.Type}
	}
	return nil
}

// SupportsNativeEntry reports whether the Spec advertises passthrough for a
// public protocol entry ("chat", "messages", "responses").
func (s Spec) SupportsNativeEntry(entry string) bool {
	for _, value := range s.NativeEntries {
		if value == entry {
			return true
		}
	}
	return false
}

type AuthBlock struct {
	Type  AuthType `yaml:"type" json:"type"`
	Login string   `yaml:"login" json:"login"` // browser | device_code | paste | none
}

type Capabilities struct {
	Chat         bool `yaml:"chat" json:"chat"`
	Stream       bool `yaml:"stream" json:"stream"`
	Tools        bool `yaml:"tools" json:"tools"`
	Images       bool `yaml:"images" json:"images"`
	Reasoning    bool `yaml:"reasoning" json:"reasoning"`
	ModelCatalog bool `yaml:"model_catalog" json:"model_catalog"`
	Usage        bool `yaml:"usage" json:"usage"`
	Login        bool `yaml:"login" json:"login"`
	BrowserLogin bool `yaml:"browser_login" json:"browser_login"`
	PATLogin     bool `yaml:"pat_login" json:"pat_login"`
	ImportExport bool `yaml:"import_export" json:"import_export"`
	// Protocol and media capabilities mirror providers.CapabilityMatrix.
	// Declaring them without a validated adapter implementation is invalid.
	Embeddings bool `yaml:"embeddings,omitempty" json:"embeddings,omitempty"`
	Gemini     bool `yaml:"gemini,omitempty" json:"gemini,omitempty"`
	Audio      bool `yaml:"audio,omitempty" json:"audio,omitempty"`
	Video      bool `yaml:"video,omitempty" json:"video,omitempty"`
}

type Region struct {
	ID            string `yaml:"id" json:"id"`
	Label         string `yaml:"label" json:"label"`
	ChatBase      string `yaml:"chat_base" json:"chat_base,omitempty"`
	BillingBase   string `yaml:"billing_base" json:"billing_base,omitempty"`
	AuthBase      string `yaml:"auth_base" json:"auth_base,omitempty"`
	DefaultDomain string `yaml:"default_domain" json:"default_domain,omitempty"`
}

type CatalogBlock struct {
	Source CatalogSource `yaml:"source" json:"source"`
	Path   string        `yaml:"path" json:"path,omitempty"`
}

type QuotaBlock struct {
	Probe QuotaProbe `yaml:"probe" json:"probe"`
}

// Validate checks required Spec fields.
func (s Spec) Validate() error {
	if strings.TrimSpace(s.ID) == "" {
		return fmt.Errorf("spec.id is required")
	}
	if strings.TrimSpace(s.Label) == "" {
		return fmt.Errorf("spec.label is required")
	}
	if s.Runtime == "" {
		return fmt.Errorf("spec.runtime is required")
	}
	if s.Dialect == "" {
		return fmt.Errorf("spec.dialect is required")
	}
	switch s.Dialect {
	case DialectOpenAIChat, DialectAnthropic, DialectResponses, DialectCOSY, DialectSolo, DialectPrivate, DialectAuto:
	default:
		return fmt.Errorf("spec.dialect %q unknown", s.Dialect)
	}
	for _, authType := range s.EffectiveAuthTypes() {
		switch authType {
		case AuthNone, AuthOAuth, AuthPAT, AuthNative:
		default:
			return fmt.Errorf("spec.auth type %q unknown", authType)
		}
	}
	if len(s.NativeEntries) > 0 {
		seen := map[string]struct{}{}
		for _, entry := range s.NativeEntries {
			switch entry {
			case "chat", "messages", "responses":
			default:
				return fmt.Errorf("spec.native_entries value %q unknown", entry)
			}
			if _, dup := seen[entry]; dup {
				return fmt.Errorf("spec.native_entries value %q duplicated", entry)
			}
			seen[entry] = struct{}{}
		}
	}
	if len(s.Regions) == 0 {
		return fmt.Errorf("spec.regions must be non-empty")
	}
	regionIDs := make(map[string]struct{}, len(s.Regions))
	for _, region := range s.Regions {
		id := strings.TrimSpace(region.ID)
		if id == "" {
			return fmt.Errorf("spec.regions id is required")
		}
		if _, dup := regionIDs[id]; dup {
			return fmt.Errorf("spec.regions id %q duplicated", id)
		}
		regionIDs[id] = struct{}{}
	}
	if s.DefaultRegion != "" {
		if _, ok := regionIDs[s.DefaultRegion]; !ok {
			return fmt.Errorf("spec.default_region %q is not declared in regions", s.DefaultRegion)
		}
	}
	if s.TransformProfile == "" {
		return fmt.Errorf("spec.transform_profile is required")
	}
	switch s.TransformProfile {
	case ProfileNone, ProfileCompat, ProfileStrict:
	default:
		return fmt.Errorf("spec.transform_profile %q unknown", s.TransformProfile)
	}
	if s.Capabilities.Stream && !s.Capabilities.Chat {
		return fmt.Errorf("spec.capabilities.stream requires chat")
	}
	if s.Capabilities.Embeddings || s.Capabilities.Gemini || s.Capabilities.Audio || s.Capabilities.Video {
		return fmt.Errorf("spec declares protocol or media capability without a validated implementation")
	}
	if s.Capabilities.BrowserLogin && !s.Capabilities.Login {
		return fmt.Errorf("spec.capabilities.browser_login requires login")
	}
	return nil
}
