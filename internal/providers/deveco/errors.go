package deveco

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

var bearerPattern = regexp.MustCompile(`(?i)bearer\s+\S+`)

func redactSecrets(text string) string {
	if text == "" {
		return text
	}
	return bearerPattern.ReplaceAllString(text, "Bearer [redacted]")
}

// classification is the detailed verdict the adapter maps onto a providers.Error.
type classification struct {
	Kind    string
	Status  int
	Message string
	Code    string
}

// DevEco gateway error names, from the reference upstream-error.ts.
var (
	creditTypes = map[string]bool{
		"CreditInsufficient": true, "CreditAccountNotFound": true,
		"CreditAccountUnavailable": true, "CreditServiceUnavailable": true,
	}
	creditCodes = map[string]bool{"insufficient_credit": true, "CreditExhausted": true}
	creditText  = regexp.MustCompile(`(?i)CreditInsufficient|CreditAccountNotFound|CreditAccountUnavailable|CreditServiceUnavailable|insufficient_credit|credits?[_\s-]?exhausted`)

	modelTypes = map[string]bool{"InvalidModel": true, "ModelNotFound": true, "ModelNotFoundError": true}
	modelCodes = map[string]bool{"model_not_found": true, "InvalidModel": true}

	queueTypes = map[string]bool{"QueueCapacityExceeded": true, "QueueFull": true, "QueueExceeded": true}
	queueCodes = map[string]bool{"QueueCapacityExceeded": true, "queue_full": true, "rate_limit_exceeded": true}
)

type errorNode struct {
	Type    string `json:"type"`
	Code    any    `json:"code"`
	Message string `json:"message"`
}

// asErrorNode pulls the error object out of a DevEco response body.
func asErrorNode(body string) (errorNode, bool) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return errorNode{}, false
	}
	var top map[string]json.RawMessage
	if json.Unmarshal([]byte(trimmed), &top) != nil {
		return errorNode{}, false
	}
	node := top
	if nested, ok := top["error"]; ok {
		var m map[string]json.RawMessage
		if json.Unmarshal(nested, &m) == nil && m != nil {
			node = m
		}
	}
	var out errorNode
	raw, _ := json.Marshal(node)
	_ = json.Unmarshal(raw, &out)
	return out, true
}

func codeString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case float64:
		return intToString(int(v))
	}
	return ""
}

// classifyDetailed is the full verdict used by chat. Classify (the
// ErrorClassifier capability) drops Code.
func classifyDetailed(status int, body string) classification {
	safe := redactSecrets(strings.TrimSpace(body))
	message := humanMessage(safe)
	node, _ := asErrorNode(safe)
	typ := strings.TrimSpace(node.Type)
	code := codeString(node.Code)

	lowerMsg := strings.ToLower(message)
	lowerTyp := strings.ToLower(typ)
	lowerCode := strings.ToLower(code)

	// Credit exhaustion first: the message may mention quota words too.
	if creditTypes[typ] || creditCodes[code] || creditTypes[code] || creditCodes[typ] || creditText.MatchString(message) {
		return classification{Kind: accounts.KindQuota, Status: http.StatusTooManyRequests, Message: firstNonEmpty(message, "deveco credits exhausted; top up and retry"), Code: "insufficient_credit"}
	}
	if modelTypes[typ] || modelCodes[code] || modelTypes[code] || modelCodes[typ] {
		return classification{Kind: accounts.KindModelNotAvailable, Status: http.StatusNotFound, Message: firstNonEmpty(message, "deveco model is not available")}
	}
	if queueTypes[typ] || queueCodes[code] || queueTypes[code] || queueCodes[typ] || strings.Contains(lowerMsg, "queue capacity exceeded") {
		return classification{Kind: accounts.KindRateLimit, Status: http.StatusTooManyRequests, Message: firstNonEmpty(message, "deveco queue is full; retry shortly"), Code: providers.CodeUpstreamQueued}
	}
	if strings.Contains(lowerTyp, "invalidmodel") || strings.Contains(lowerCode, "invalidmodel") {
		return classification{Kind: accounts.KindModelNotAvailable, Status: http.StatusNotFound, Message: firstNonEmpty(message, "deveco model is not available")}
	}
	if status == http.StatusUnauthorized {
		return classification{Kind: accounts.KindAuth, Status: status, Message: firstNonEmpty(message, "deveco credentials rejected")}
	}
	if status == http.StatusTooManyRequests {
		return classification{Kind: accounts.KindRateLimit, Status: status, Message: firstNonEmpty(message, "deveco rate limited")}
	}
	if status >= 400 && status < 500 {
		return classification{Kind: accounts.KindInvalidRequest, Status: status, Message: firstNonEmpty(message, safe)}
	}
	if status >= 500 || status == 0 {
		return classification{Kind: accounts.KindUnavailable, Status: http.StatusBadGateway, Message: firstNonEmpty(message, "deveco upstream unavailable")}
	}
	return classification{}
}

// Classify is the ErrorClassifier capability: maps DevEco gateway errors onto
// the executor taxonomy.
func Classify(status int, body string) providers.ClassifiedError {
	c := classifyDetailed(status, body)
	if c.Kind == "" {
		return providers.ClassifiedError{}
	}
	return providers.ClassifiedError{Kind: c.Kind, Status: c.Status, Message: c.Message}
}

// providerErrorFromClassified converts a detailed classification into the
// typed error the executor reasons about (it carries Code for queue errors).
func providerErrorFromClassified(c classification) *providers.Error {
	if c.Kind == "" {
		return nil
	}
	return &providers.Error{Kind: c.Kind, Status: c.Status, Code: c.Code, Message: c.Message}
}

// humanMessage keeps only prose: a raw JSON blob or a stack trace is not a
// message the client can read.
func humanMessage(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return ""
	}
	if strings.Contains(trimmed, "\n    at ") {
		return ""
	}
	return trimmed
}
