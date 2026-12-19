package command

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// Credential is the canonical storage payload for provider=command.
//
// Command Code authenticates with a single user_… Bearer key that the CLI and
// the API share. There is no refresh token, device seed, or org binding; the
// optional identity fields are cached for display only.
type Credential struct {
	Format  string `json:"format"`
	APIKey  string `json:"api_key"`
	BaseURL string `json:"base_url,omitempty"`
	UserID  string `json:"user_id,omitempty"`
	Email   string `json:"email,omitempty"`
	Name    string `json:"name,omitempty"`
}

// FormatAPIKey trims a pasted key. Command Code keys are used verbatim; this
// only strips an accidental surrounding whitespace or an inline "Bearer ".
func FormatAPIKey(rawKey string) string {
	key := strings.TrimSpace(rawKey)
	key = strings.TrimPrefix(key, "Bearer ")
	key = strings.TrimPrefix(key, "bearer ")
	return strings.TrimSpace(key)
}

// DecodeCredential accepts either the canonical flat form or a camelCase /
// aliased bundle (so a pasted {"apiKey":…} or {"token":…} still imports).
func DecodeCredential(payload []byte) (Credential, error) {
	var flat Credential
	if err := json.Unmarshal(payload, &flat); err == nil && strings.TrimSpace(flat.APIKey) != "" {
		flat.APIKey = FormatAPIKey(flat.APIKey)
		if flat.Format == "" {
			flat.Format = CredentialFormat
		}
		return flat, nil
	}
	var alias struct {
		Format      string `json:"format"`
		APIKey      string `json:"api_key"`
		APIKeyCamel string `json:"apiKey"`
		Key         string `json:"key"`
		Token       string `json:"token"`
		UserID      string `json:"user_id"`
		UserIDCamel string `json:"userId"`
		Email       string `json:"email"`
		Name        string `json:"name"`
		BaseURL     string `json:"base_url"`
		BaseURLCam  string `json:"baseUrl"`
	}
	if err := json.Unmarshal(payload, &alias); err == nil {
		key := firstNonEmpty(alias.APIKey, alias.APIKeyCamel, alias.Key, alias.Token)
		if strings.TrimSpace(key) != "" {
			return Credential{
				Format:  firstNonEmpty(alias.Format, CredentialFormat),
				APIKey:  FormatAPIKey(key),
				BaseURL: firstNonEmpty(alias.BaseURL, alias.BaseURLCam),
				UserID:  firstNonEmpty(alias.UserID, alias.UserIDCamel),
				Email:   alias.Email,
				Name:    alias.Name,
			}, nil
		}
	}
	return Credential{}, fmt.Errorf("command credential requires an api key")
}

func (c Credential) Encode() ([]byte, error) {
	c.Format = CredentialFormat
	c.APIKey = FormatAPIKey(c.APIKey)
	if strings.TrimSpace(c.BaseURL) == "" {
		c.BaseURL = BaseURL
	}
	return json.Marshal(c)
}

// Ready reports whether the credential can be used.
func (c Credential) Ready() bool {
	return strings.TrimSpace(c.APIKey) != ""
}

// ValidateCredential is the CredentialCodec entry point.
func ValidateCredential(payload []byte) error {
	credential, err := DecodeCredential(payload)
	if err != nil {
		return err
	}
	key := strings.TrimSpace(credential.APIKey)
	if key == "" {
		return fmt.Errorf("command credential requires an api key")
	}
	if !strings.HasPrefix(key, KeyPrefix) {
		return fmt.Errorf("command api key must start with %q", KeyPrefix)
	}
	if _, _, err := credential.explicitBase(); err != nil {
		return err
	}
	return nil
}

// acceptChatBase reports whether an explicit base URL may be used. Tests in
// this package replace it to allow httptest's local http origin.
var acceptChatBase = func(parsed *url.URL) bool {
	if parsed == nil || parsed.Host == "" || !strings.EqualFold(parsed.Scheme, "https") {
		return false
	}
	return rejectOverrideHost(parsed.Hostname()) == nil
}

func rejectOverrideHost(host string) error {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return fmt.Errorf("command base_url host is required")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("command base_url must not target loopback hosts")
	}
	if host == "metadata.google.internal" || strings.HasSuffix(host, ".metadata.google.internal") {
		return fmt.Errorf("command base_url must not target cloud metadata")
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return nil
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || isSharedAddressSpace(ip) {
		return fmt.Errorf("command base_url must not target loopback, private, link-local, multicast, or unspecified addresses")
	}
	return nil
}

// isSharedAddressSpace reports RFC 6598 CGNAT (100.64.0.0/10).
func isSharedAddressSpace(ip net.IP) bool {
	ip4 := ip.To4()
	return ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
}

// explicitBase returns a validated override. ok is false when unset.
func (c Credential) explicitBase() (string, bool, error) {
	raw := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if raw == "" {
		return "", false, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || !acceptChatBase(parsed) {
		return "", false, fmt.Errorf("command base_url must be an https URL")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false, fmt.Errorf("command base_url must not carry credentials, a query, or a fragment")
	}
	return raw, true, nil
}

// SafeBaseURL returns a validated override or the official BaseURL when the
// credential override is empty or poisoned.
func (c Credential) SafeBaseURL() string {
	if base, ok, err := c.explicitBase(); err == nil && ok {
		return base
	}
	return BaseURL
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
