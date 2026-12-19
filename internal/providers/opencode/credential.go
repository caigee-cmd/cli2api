package opencode

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// Credential is the canonical storage payload for provider=opencode.
//
// Auth is one API key. Region on the account selects Go or Zen. BaseURL is
// optional and only replaces the official origin; the console does not ask
// for one.
type Credential struct {
	Format  string `json:"format"`
	APIKey  string `json:"api_key"`
	BaseURL string `json:"base_url,omitempty"`
}

// FormatAPIKey trims a pasted key and an accidental Bearer prefix.
func FormatAPIKey(raw string) string {
	key := strings.TrimSpace(raw)
	key = strings.TrimPrefix(key, "Bearer ")
	key = strings.TrimPrefix(key, "bearer ")
	return strings.TrimSpace(key)
}

// DecodeCredential accepts the canonical form or a small set of aliases so a
// pasted {"apiKey":…} or {"token":…} still imports.
func DecodeCredential(payload []byte) (Credential, error) {
	var alias struct {
		Format       string `json:"format"`
		APIKey       string `json:"api_key"`
		APIKeyCamel  string `json:"apiKey"`
		Key          string `json:"key"`
		Token        string `json:"token"`
		BaseURL      string `json:"base_url"`
		BaseURLCamel string `json:"baseUrl"`
	}
	if err := json.Unmarshal(payload, &alias); err != nil {
		return Credential{}, fmt.Errorf("opencode credential is not valid json")
	}
	key := firstNonEmpty(alias.APIKey, alias.APIKeyCamel, alias.Key, alias.Token)
	if strings.TrimSpace(key) == "" {
		return Credential{}, fmt.Errorf("opencode credential requires an api key")
	}
	return Credential{
		Format:  firstNonEmpty(alias.Format, CredentialFormat),
		APIKey:  FormatAPIKey(key),
		BaseURL: strings.TrimSpace(firstNonEmpty(alias.BaseURL, alias.BaseURLCamel)),
	}, nil
}

func (c Credential) Encode() ([]byte, error) {
	c.Format = CredentialFormat
	c.APIKey = FormatAPIKey(c.APIKey)
	c.BaseURL = strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	return json.Marshal(c)
}

// Ready reports whether the credential can authenticate a request.
func (c Credential) Ready() bool {
	return strings.TrimSpace(c.APIKey) != ""
}

// acceptChatBase reports whether an explicit base URL may be used. Tests in
// this package replace it to allow httptest's local http origin. Production
// keeps https-only and rejects link-local / metadata / multicast hosts even
// though the override is admin-configured.
var acceptChatBase = func(parsed *url.URL) bool {
	if parsed == nil || parsed.Host == "" || !strings.EqualFold(parsed.Scheme, "https") {
		return false
	}
	return rejectOverrideHost(parsed.Hostname()) == nil
}

func rejectOverrideHost(host string) error {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return fmt.Errorf("opencode base_url host is required")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("opencode base_url must not target loopback hosts")
	}
	if host == "metadata.google.internal" || strings.HasSuffix(host, ".metadata.google.internal") {
		return fmt.Errorf("opencode base_url must not target cloud metadata")
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return nil
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || isSharedAddressSpace(ip) {
		return fmt.Errorf("opencode base_url must not target loopback, private, link-local, multicast, or unspecified addresses")
	}
	return nil
}

// isSharedAddressSpace reports RFC 6598 CGNAT (100.64.0.0/10).
func isSharedAddressSpace(ip net.IP) bool {
	ip4 := ip.To4()
	return ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
}

// explicitBase returns a validated override. ok is false when the credential
// does not set one.
func (c Credential) explicitBase() (string, bool, error) {
	raw := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if raw == "" {
		return "", false, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || !acceptChatBase(parsed) {
		return "", false, fmt.Errorf("opencode base_url must be an https URL")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false, fmt.Errorf("opencode base_url must not carry credentials, a query, or a fragment")
	}
	return raw, true, nil
}

// ValidateCredential is the CredentialCodec entry point.
func ValidateCredential(payload []byte) error {
	credential, err := DecodeCredential(payload)
	if err != nil {
		return err
	}
	if !credential.Ready() {
		return fmt.Errorf("opencode credential requires an api key")
	}
	if _, _, err := credential.explicitBase(); err != nil {
		return err
	}
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
