package opencode

import "strings"

const (
	protoChat      = "chat"
	protoAnthropic = "anthropic"
	protoResponses = "responses"
)

type protocolRule struct {
	pattern  string
	protocol string
}

// goRules and zenRules are the official gateway tables. First match wins.
// Anything else stays on Chat Completions. There is no operator override.
func goRules() []protocolRule {
	return []protocolRule{
		{pattern: "grok-*", protocol: protoResponses},
		{pattern: "gpt-*", protocol: protoResponses},
		{pattern: "muse-spark-*", protocol: protoResponses},
		{pattern: "minimax-*", protocol: protoAnthropic},
		{pattern: "qwen*", protocol: protoAnthropic},
	}
}

func zenRules() []protocolRule {
	return []protocolRule{
		{pattern: "grok-*", protocol: protoResponses},
		{pattern: "gpt-*", protocol: protoResponses},
		{pattern: "muse-spark-*", protocol: protoResponses},
		{pattern: "claude-*", protocol: protoAnthropic},
		{pattern: "qwen3.8-max", protocol: protoChat},
		{pattern: "qwen*", protocol: protoAnthropic},
	}
}

func rulesForRegion(region string) []protocolRule {
	if strings.EqualFold(strings.TrimSpace(region), RegionZen) {
		return zenRules()
	}
	return goRules()
}

// routeProtocol picks the upstream wire for one catalog id. Gemini and
// System One ids are not on the standard gateway.
func routeProtocol(region, model string) (string, error) {
	normalized := normalizeModel(model)
	if normalized == "" {
		return "", errModelRequired()
	}
	if unsupportedModel(normalized) {
		return "", errUnsupportedModel(modelID(model))
	}
	for _, rule := range rulesForRegion(region) {
		if protocolPatternMatches(rule.pattern, normalized) {
			return rule.protocol, nil
		}
	}
	return protoChat, nil
}

func unsupportedModel(normalized string) bool {
	return strings.HasPrefix(normalized, "gemini-") || strings.HasPrefix(normalized, "jev-")
}

func protocolPatternMatches(pattern, model string) bool {
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	if pattern == "" || model == "" {
		return false
	}
	if pattern == "*" {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(model, strings.TrimSuffix(pattern, "*"))
	}
	return model == pattern
}

// modelID strips a provider prefix and keeps the upstream spelling.
func modelID(model string) string {
	model = strings.TrimSpace(model)
	lower := strings.ToLower(model)
	for _, prefix := range []string{"opencode-go/", "opencode_go/", "opencode/"} {
		if strings.HasPrefix(lower, prefix) {
			return strings.TrimSpace(model[len(prefix):])
		}
	}
	return model
}

func normalizeModel(model string) string {
	return strings.ToLower(modelID(model))
}
