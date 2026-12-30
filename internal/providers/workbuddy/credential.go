// Package workbuddy implements the WorkBuddy / CodeBuddy in-process provider.
// Protocol constants live only in this package.
package workbuddy

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	CredentialFormat = "workbuddy-oauth-v1"
	// AccountsFormat is the multi-account export produced by workbuddy2api-hub.
	AccountsFormat = "workbuddy-accounts"

	DomainCN     = "codebuddy.cn"
	DomainGlobal = "workbuddy.ai"

	ChatBaseCN     = "https://www.workbuddy.cn"
	ChatBaseGlobal = "https://www.workbuddy.ai"
	BillingBaseCN  = "https://www.workbuddy.cn"

	// UserAgent is the CN CLI/chat UA the current desktop sends: app token,
	// edition token, then the bundled CLI. Origin/Referer stay region-specific
	// and must never mix CN with Global. All client versions live here.
	// CLIVersion is the unpacked @tencent-ai/codebuddy-code package version
	// bundled in desktop 5.11.3 / 5.11.4 (2.176.0). The desktop app version,
	// not the bundled CLI version, is the UA/version segment.
	CLIVersion = "2.176.0"
	UserAgent  = "WorkBuddy/" + DesktopVersionCN + " WorkBuddy/" + DesktopVersionCN + " CLI/" + DesktopCLIVersionCN

	// OpenAI Node SDK fingerprint the official CLI attaches to chat.
	// Values are the SDK 6.25.0 defaults shipped with that CLI package.
	// The host OS and architecture stay fixed: a gateway must not leak
	// its own platform into the upstream fingerprint.
	CLIStainlessLang           = "js"
	CLIStainlessPackageVersion = "6.25.0"
	CLIStainlessOS             = "MacOS"
	CLIStainlessArch           = "arm64"
	CLIStainlessRuntime        = "node"
	CLIStainlessRuntimeVersion = "v22.21.1"
	CLIStainlessRetryCount     = "0"
	CLIStainlessTimeout        = "1200"

	// Desktop clients ship separately per edition. Their UA is three-part:
	// app token, edition token, then the CLI bundled inside that desktop
	// build. The current official builds are CN 5.11.3 and Global 5.11.4;
	// both bundle CLI 2.176.0.
	DesktopVersionGlobal    = "5.11.4"
	DesktopCLIVersionGlobal = "2.176.0"
	DesktopVersionCN        = "5.11.3"
	DesktopCLIVersionCN     = "2.176.0"
	DesktopUserAgentGlobal  = "WorkBuddy/" + DesktopVersionGlobal + " workbuddy-ai/" + DesktopVersionGlobal + " CLI/" + DesktopCLIVersionGlobal
	DesktopUserAgentCN      = UserAgent
	// DaemonUserAgentGlobal is the background-service UA: the global edition's
	// applicationName is used for both app segments. CN equals UserAgent.
	DaemonUserAgentGlobal = "workbuddy-ai/" + DesktopVersionGlobal + " workbuddy-ai/" + DesktopVersionGlobal + " CLI/" + DesktopCLIVersionGlobal

	// IDEVersion is the CodeBuddy IDE plugin release, kept with the others.
	IDEVersion = "2.176.0"

	// DesktopVersion/DesktopUserAgent are for /v3/config only (Global). Live
	// A/B showed the same Global account returns the IDE dropdown (incl.
	// deepseek-v4.1-flash) with a desktop UA, but the CLI UA returns a
	// different model set.
	DesktopVersion   = DesktopVersionGlobal
	DesktopUserAgent = DesktopUserAgentGlobal

	productTypeCLI           = "CLI"
	agentIntentDefault       = "craft"
	agentPurposeConversation = "conversation"
	agentRuntimeOther        = "local-agent"
	agentTypeMain            = "main"

	pathAuthState    = "/v2/plugin/auth/state"
	pathAuthToken    = "/v2/plugin/auth/token"
	pathAuthAccount  = "/v2/plugin/login/account"
	pathTokenRefresh = "/v2/plugin/auth/token/refresh"
	pathChat         = "/v2/chat/completions"
	// CN still serves the console catalog to Bearer tokens. Global's
	// /console/enterprises/personal/models is an OIDC page: unauthenticated
	// 302 to Keycloak, authenticated 500 HTML. The plugin JSON catalog is
	// /v2/enterprises/personal/models. The IDE model dropdown is not that
	// catalog: desktop loads authenticated GET /v3/config (product config).
	pathModelsCN      = "/console/enterprises/personal/models"
	pathModelsGlobal  = "/v2/enterprises/personal/models"
	pathProductConfig = "/v3/config"
	pathUserResource  = "/v2/billing/meter/get-user-resource"
	pathDailyCheckin  = "/v2/billing/meter/daily-checkin"

	sessionDeadCode         = 12153
	sessionDeadText         = "Offline user session not found"
	genericBadRequestCode   = 11101
	missingSystemPromptCode = 11128
	missingSystemPromptText = "first message is not system prompt"
	toolCallSequenceCode    = 11148
	toolCallSequenceText    = "tool calls and tool results do not match"
	// modelUnavailableCode means this account's product configuration does not
	// contain the requested model. It is model-scoped availability, not a bad
	// client request, so another member of an aggregation may still serve it.
	modelUnavailableCode    = 11102
	modelProviderOutageCode = 11134
	sensitiveContentCodeCN  = 12001
	sensitiveContentCodeEN  = 12002

	// rateLimitCode marks a usage limit whose response carries the absolute
	// reset timestamp. Cooling down for the generic rate-limit fallback would
	// retry a few seconds later and burn further quota.
	rateLimitCode = 6004
)

// quotaResetLocation is the fixed zone WorkBuddy uses for the reset timestamp
// in its CN usage-limit message ("... UTC+8 重置"). It is a var because
// time.FixedZone returns a *time.Location, which cannot be a constant.
var quotaResetLocation = time.FixedZone("UTC+8", 8*60*60)

// Credential is the canonical storage payload shape.
type Credential struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresAt    int64  `json:"expires_at"`
	Domain       string `json:"domain"`
	UID          string `json:"uid"`
	EnterpriseID string `json:"enterprise_id"`
	Nickname     string `json:"nickname"`
}

// DecodeCredential accepts both the canonical flat payload and the nested
// {account, auth} export shape.
func DecodeCredential(payload []byte) (Credential, error) {
	var nested struct {
		Account struct {
			UID          string `json:"uid"`
			EnterpriseID string `json:"enterpriseId"`
			Nickname     string `json:"nickname"`
		} `json:"account"`
		Auth struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresAt    int64  `json:"expiresAt"`
			Domain       string `json:"domain"`
		} `json:"auth"`
	}
	if err := json.Unmarshal(payload, &nested); err == nil &&
		(nested.Auth.AccessToken != "" || nested.Account.UID != "") {
		return Credential{
			AccessToken:  nested.Auth.AccessToken,
			RefreshToken: nested.Auth.RefreshToken,
			ExpiresAt:    nested.Auth.ExpiresAt,
			Domain:       nested.Auth.Domain,
			UID:          nested.Account.UID,
			EnterpriseID: nested.Account.EnterpriseID,
			Nickname:     nested.Account.Nickname,
		}, nil
	}
	var flat struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresAt    int64  `json:"expires_at"`
		Domain       string `json:"domain"`
		UID          string `json:"uid"`
		EnterpriseID string `json:"enterprise_id"`
		Nickname     string `json:"nickname"`
	}
	if err := json.Unmarshal(payload, &flat); err == nil && flat.AccessToken != "" {
		return Credential{
			AccessToken:  flat.AccessToken,
			RefreshToken: flat.RefreshToken,
			ExpiresAt:    flat.ExpiresAt,
			Domain:       flat.Domain,
			UID:          flat.UID,
			EnterpriseID: flat.EnterpriseID,
			Nickname:     flat.Nickname,
		}, nil
	}
	// Also accept flat upstream-style camelCase keys.
	var camel struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresAt    int64  `json:"expiresAt"`
		Domain       string `json:"domain"`
		UID          string `json:"uid"`
		EnterpriseID string `json:"enterpriseId"`
		Nickname     string `json:"nickname"`
	}
	if err := json.Unmarshal(payload, &camel); err == nil && camel.AccessToken != "" {
		return Credential(camel), nil
	}
	return Credential{}, fmt.Errorf("workbuddy credential requires access_token")
}

func (c Credential) Encode() ([]byte, error) {
	return json.Marshal(c)
}

func (c Credential) Ready() bool {
	return strings.TrimSpace(c.AccessToken) != "" && strings.TrimSpace(c.UID) != ""
}

func (c Credential) ChatBase() string {
	if c.IsGlobal() {
		return ChatBaseGlobal
	}
	return ChatBaseCN
}

// productConfigPath is the IDE dropdown source (CloudProductManager /v3/config).
func (c Credential) productConfigPath() string {
	return pathProductConfig
}

func isCLIAgent(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "cli", "codebuddy", "workbuddy":
		return true
	default:
		return false
	}
}

func (c Credential) BillingBase() string {
	if c.IsGlobal() {
		return ChatBaseGlobal
	}
	return BillingBaseCN
}

// ValidateCredential enforces the import contract: token plus uid are required
// for an account to be ready. A missing uid is stored but never ready.
func ValidateCredential(payload []byte) error {
	credential, err := DecodeCredential(payload)
	if err != nil {
		return err
	}
	if strings.TrimSpace(credential.AccessToken) == "" {
		return fmt.Errorf("workbuddy credential requires accessToken")
	}
	return nil
}

func (c Credential) IsGlobal() bool {
	domain := strings.ToLower(strings.TrimSpace(c.Domain))
	if domain == "" {
		return false
	}
	// CN editions: codebuddy.cn and workbuddy.cn (and subdomains).
	// Check before the generic "workbuddy" substring so www.workbuddy.cn
	// is not misclassified as Global.
	if strings.Contains(domain, DomainCN) || strings.Contains(domain, "workbuddy.cn") {
		return false
	}
	return strings.Contains(domain, DomainGlobal) || strings.Contains(domain, "workbuddy.com") ||
		strings.Contains(domain, "workbuddy")
}

// DesktopUserAgentFor returns the CLI/chat UA for the account's edition.
func DesktopUserAgentFor(global bool) string {
	if global {
		return DesktopUserAgentGlobal
	}
	return DesktopUserAgentCN
}

// DaemonUserAgentFor returns the background-service UA for the account's edition.
func DaemonUserAgentFor(global bool) string {
	if global {
		return DaemonUserAgentGlobal
	}
	return UserAgent
}

// DesktopVersionFor returns the desktop app version sent as X-IDE-Version and
// X-Client-Version.
func DesktopVersionFor(global bool) string {
	if global {
		return DesktopVersionGlobal
	}
	return DesktopVersionCN
}
