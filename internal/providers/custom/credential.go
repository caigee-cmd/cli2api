package custom

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// Credential is the canonical storage payload for provider=custom.
//
// One credential is one endpoint: BaseURL plus the key the endpoint expects.
// Protocol pins the wire (openai, anthropic, responses, or auto) and Models is
// the optional manual catalog, used when the endpoint has no useful /models
// route.
type Credential struct {
	Format   string     `json:"format"`
	APIKey   string     `json:"api_key,omitempty"`
	BaseURL  string     `json:"base_url"`
	Protocol string     `json:"protocol,omitempty"`
	Models   []string   `json:"models,omitempty"`
	Usage    UsageQuery `json:"usage_query,omitempty"`
}

// UsageQuery is the CC Switch-style balance probe for this endpoint.
// Template selects a built-in script. Template "custom" runs Script, which
// has the same shape as a CC Switch usage script: a request plus an extractor.
// Enabled false (the default) does not call upstream.
type UsageQuery struct {
	Enabled        bool   `json:"enabled"`
	Template       string `json:"template,omitempty"`
	Script         string `json:"script,omitempty"`
	AccessToken    string `json:"access_token,omitempty"`
	UserID         string `json:"user_id,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

// FormatAPIKey trims a pasted key and an accidental Bearer prefix.
func FormatAPIKey(raw string) string {
	key := strings.TrimSpace(raw)
	key = strings.TrimPrefix(key, "Bearer ")
	key = strings.TrimPrefix(key, "bearer ")
	return strings.TrimSpace(key)
}

// DecodeCredential accepts the canonical form plus common aliases so a pasted
// {"apiKey":…,"apiBase":…} still imports. The key is optional: local gateways
// such as Ollama need no credential.
func DecodeCredential(payload []byte) (Credential, error) {
	var alias struct {
		Format       string     `json:"format"`
		APIKey       string     `json:"api_key"`
		APIKeyCamel  string     `json:"apiKey"`
		Key          string     `json:"key"`
		Token        string     `json:"token"`
		BaseURL      string     `json:"base_url"`
		BaseURLCamel string     `json:"baseUrl"`
		APIBase      string     `json:"api_base"`
		APIBaseCamel string     `json:"apiBase"`
		Endpoint     string     `json:"endpoint"`
		Protocol     string     `json:"protocol"`
		WireAPI      string     `json:"wire_api"`
		Models       []string   `json:"models"`
		Usage        UsageQuery `json:"usage_query"`
		UsageCamel   UsageQuery `json:"usageQuery"`
	}
	if err := json.Unmarshal(payload, &alias); err != nil {
		return Credential{}, fmt.Errorf("custom credential is not valid json")
	}
	base := firstNonEmpty(alias.BaseURL, alias.BaseURLCamel, alias.APIBase, alias.APIBaseCamel, alias.Endpoint)
	if strings.TrimSpace(base) == "" {
		return Credential{}, fmt.Errorf("custom credential requires a base url")
	}
	protocol, err := NormalizeProtocol(firstNonEmpty(alias.Protocol, alias.WireAPI))
	if err != nil {
		return Credential{}, err
	}
	credential := Credential{
		Format:   firstNonEmpty(alias.Format, CredentialFormat),
		APIKey:   FormatAPIKey(firstNonEmpty(alias.APIKey, alias.APIKeyCamel, alias.Key, alias.Token)),
		BaseURL:  strings.TrimRight(strings.TrimSpace(base), "/"),
		Protocol: protocol,
		Models:   NormalizeModels(alias.Models),
		Usage:    firstUsage(alias.Usage, alias.UsageCamel),
	}
	if _, err := credential.BaseURLValue(); err != nil {
		return Credential{}, err
	}
	credential.Usage, err = NormalizeUsage(credential.Usage)
	if err != nil {
		return Credential{}, err
	}
	return credential, nil
}

func (c Credential) Encode() ([]byte, error) {
	c.Format = CredentialFormat
	c.APIKey = FormatAPIKey(c.APIKey)
	c.BaseURL = strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	c.Protocol = firstNonEmpty(c.Protocol, ProtocolOpenAI)
	c.Models = NormalizeModels(c.Models)
	usage, err := NormalizeUsage(c.Usage)
	if err != nil {
		return nil, err
	}
	c.Usage = usage
	return json.Marshal(c)
}

// Ready reports whether the credential can reach an endpoint at all. An empty
// key is allowed for unauthenticated local gateways.
func (c Credential) Ready() bool {
	return strings.TrimSpace(c.BaseURL) != ""
}

// NormalizeProtocol accepts the four wire selectors. An empty value is
// OpenAI chat completions, the dialect nearly every compatible endpoint speaks.
func NormalizeProtocol(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ProtocolOpenAI:
		return ProtocolOpenAI, nil
	case ProtocolAnthropic:
		return ProtocolAnthropic, nil
	case ProtocolResponses:
		return ProtocolResponses, nil
	case ProtocolAuto:
		return ProtocolAuto, nil
	default:
		return "", fmt.Errorf("custom protocol must be openai, anthropic, responses, or auto")
	}
}

// NormalizeModels trims, deduplicates, and keeps the operator's order.
func NormalizeModels(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	seen := map[string]struct{}{}
	for _, model := range raw {
		id := strings.TrimSpace(model)
		if id == "" {
			continue
		}
		key := strings.ToLower(id)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// acceptBaseURL allows http for local gateways (Ollama, LM Studio, a LAN
// relay) and rejects credentials, queries, and fragments in the address.
// RFC1918 / loopback stay allowed: custom base_url is admin-configured for
// personal LAN models. Link-local (including 169.254.169.254 cloud metadata),
// multicast, and unspecified addresses are always rejected.
var acceptBaseURL = func(parsed *url.URL) bool {
	if parsed == nil || parsed.Host == "" {
		return false
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return rejectCustomBaseHost(parsed.Hostname()) == nil
	default:
		return false
	}
}

func rejectCustomBaseHost(host string) error {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return fmt.Errorf("custom base_url host is required")
	}
	if host == "metadata.google.internal" || strings.HasSuffix(host, ".metadata.google.internal") {
		return fmt.Errorf("custom base_url must not target cloud metadata")
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return nil
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return fmt.Errorf("custom base_url must not target link-local, multicast, or unspecified addresses")
	}
	return nil
}

// BaseURL validates and returns the endpoint root. It is a base address, not
// a full request path.
func (c Credential) BaseURLValue() (string, error) {
	raw := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if raw == "" {
		return "", fmt.Errorf("custom credential requires a base url")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil {
		return "", fmt.Errorf("custom base_url must be an http or https URL")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
	default:
		return "", fmt.Errorf("custom base_url must be an http or https URL")
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("custom base_url must be an http or https URL")
	}
	if err := rejectCustomBaseHost(parsed.Hostname()); err != nil {
		return "", err
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("custom base_url must not carry credentials, a query, or a fragment")
	}
	if path := strings.TrimRight(parsed.Path, "/"); strings.HasSuffix(strings.ToLower(path), "/chat/completions") ||
		strings.HasSuffix(strings.ToLower(path), "/messages") ||
		strings.HasSuffix(strings.ToLower(path), "/responses") {
		return "", fmt.Errorf("custom base_url must not include a request path such as /chat/completions")
	}
	return raw, nil
}

// ValidateCredential is the CredentialCodec entry point.
func ValidateCredential(payload []byte) error {
	credential, err := DecodeCredential(payload)
	if err != nil {
		return err
	}
	if !credential.Ready() {
		return fmt.Errorf("custom credential requires a base url")
	}
	if _, err := credential.BaseURLValue(); err != nil {
		return err
	}
	_, err = NormalizeProtocol(credential.Protocol)
	return err
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func firstUsage(values ...UsageQuery) UsageQuery {
	for _, value := range values {
		if value.Enabled || strings.TrimSpace(value.Template) != "" || strings.TrimSpace(value.Script) != "" {
			return value
		}
	}
	return UsageQuery{}
}

// NormalizeUsage accepts the built-in template ids and a custom script.
// An empty query is off. Enabling a template without a script is rejected
// only for "custom"; built-ins carry their own script.
func NormalizeUsage(query UsageQuery) (UsageQuery, error) {
	template := strings.ToLower(strings.TrimSpace(query.Template))
	if template == "" {
		template = TemplateOff
	}
	switch template {
	case TemplateOff, TemplateGeneric, TemplateNewAPI, TemplateNewAPIToken, TemplateSub2API, TemplateBilling, TemplateSiliconFlow, TemplateOpenRouter, TemplateCustom:
	default:
		return UsageQuery{}, fmt.Errorf("custom usage template must be off, generic, newapi, newapi-token, sub2api, billing, siliconflow, openrouter, or custom")
	}
	script := strings.TrimSpace(query.Script)
	if len(script) > maxUsageScriptBytes {
		return UsageQuery{}, fmt.Errorf("custom usage script is too long")
	}
	enabled := query.Enabled && template != TemplateOff
	if !enabled {
		return UsageQuery{}, nil
	}
	if template == TemplateCustom && script == "" {
		return UsageQuery{}, fmt.Errorf("custom usage script is required")
	}
	if template != TemplateCustom {
		script = ""
	}
	timeout := query.TimeoutSeconds
	if timeout == 0 {
		timeout = 10
	}
	if timeout < 1 || timeout > 60 {
		return UsageQuery{}, fmt.Errorf("custom usage timeout must be between 1 and 60 seconds")
	}
	return UsageQuery{
		Enabled:        true,
		Template:       template,
		Script:         script,
		AccessToken:    strings.TrimSpace(query.AccessToken),
		UserID:         strings.TrimSpace(query.UserID),
		TimeoutSeconds: timeout,
	}, nil
}
