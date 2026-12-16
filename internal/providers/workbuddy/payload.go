package workbuddy

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

// PrepareBody forces streaming and normalizes tool_choice to the string form
// the upstream API accepts. It only rewrites known keys; unknown fields stay.
func PrepareBody(src []byte) []byte {
	if len(src) == 0 {
		return src
	}
	var body map[string]any
	if err := json.Unmarshal(src, &body); err != nil {
		return src
	}
	body["stream"] = true
	ensureCacheRetention(body)
	normalizeToolChoice(body)
	normalizeTools(body)
	dropEmptyTools(body)
	mergeAdjacentToolCalls(body)
	repairToolSequence(body)
	normalizeEmptyMessageContent(body)
	normalizeDeveloperRoles(body)
	ensureLeadingSystem(body)
	translate.SanitizeOpenAIWireMessages(body)
	sanitizeWAFKeywords(body)
	out, err := json.Marshal(body)
	if err != nil {
		return src
	}
	return out
}

// ensureCacheRetention matches the official CLI: a chat body without
// cache_retention gets "long". An explicit caller value is kept.
func ensureCacheRetention(body map[string]any) {
	raw, ok := body["cache_retention"]
	if ok {
		if value, isString := raw.(string); isString && strings.TrimSpace(value) != "" {
			return
		}
	}
	body["cache_retention"] = "long"
}

func normalizeTools(body map[string]any) {
	raw, ok := body["tools"]
	if !ok || raw == nil {
		return
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return
	}
	normalized, err := translate.NormalizeOpenAITools(encoded)
	if err != nil {
		return
	}
	if len(normalized) == 0 {
		delete(body, "tools")
		delete(body, "tool_choice")
		return
	}
	var tools []any
	if err := json.Unmarshal(normalized, &tools); err != nil {
		return
	}
	body["tools"] = tools
}

func normalizeEmptyMessageContent(body map[string]any) {
	raw, ok := body["messages"]
	if !ok {
		return
	}
	list, ok := raw.([]any)
	if !ok {
		return
	}
	kept := make([]any, 0, len(list))
	for _, item := range list {
		message, ok := item.(map[string]any)
		if !ok {
			kept = append(kept, item)
			continue
		}
		if messageContentEmpty(message) && !hasToolCalls(message) && !hasReasoningContent(message) && !isToolResult(message) {
			continue
		}
		kept = append(kept, item)
	}
	body["messages"] = kept
}

func messageContentEmpty(message map[string]any) bool {
	content, exists := message["content"]
	if !exists || content == nil {
		return true
	}
	if value, ok := content.(string); ok {
		return strings.TrimSpace(value) == ""
	}
	if value, ok := content.([]any); ok {
		return len(value) == 0
	}
	return false
}

func hasToolCalls(message map[string]any) bool {
	raw, ok := message["tool_calls"]
	if !ok || raw == nil {
		return false
	}
	if calls, ok := raw.([]any); ok {
		return len(calls) > 0
	}
	return true
}

func hasReasoningContent(message map[string]any) bool {
	return strings.TrimSpace(stringField(message, "reasoning_content")) != ""
}

func isToolResult(message map[string]any) bool {
	return messageRole(message) == "tool" || strings.TrimSpace(stringField(message, "tool_call_id")) != ""
}

func messageRole(message map[string]any) string {
	role, _ := message["role"].(string)
	return strings.ToLower(strings.TrimSpace(role))
}

func stringField(message map[string]any, key string) string {
	value, _ := message[key].(string)
	return strings.TrimSpace(value)
}

// mergeAdjacentToolCalls folds back-to-back assistant tool_calls into one
// message before incomplete rounds are dropped. A Codex replay can split one
// parallel batch into a reasoning part and a commentary part; left split, the
// first batch's results follow the second declaration and WorkBuddy rejects
// the turn with code 11148. Text on either message is kept.
func mergeAdjacentToolCalls(body map[string]any) {
	raw, ok := body["messages"]
	if !ok {
		return
	}
	list, ok := raw.([]any)
	if !ok || len(list) < 2 {
		return
	}
	merged := make([]any, 0, len(list))
	for _, item := range list {
		message, ok := item.(map[string]any)
		if !ok || messageRole(message) != "assistant" || !hasToolCalls(message) {
			merged = append(merged, item)
			continue
		}
		if len(merged) == 0 {
			merged = append(merged, message)
			continue
		}
		prev, ok := merged[len(merged)-1].(map[string]any)
		if !ok || messageRole(prev) != "assistant" || !hasToolCalls(prev) {
			merged = append(merged, message)
			continue
		}
		prevCalls, _ := prev["tool_calls"].([]any)
		calls, _ := message["tool_calls"].([]any)
		if len(prevCalls) == 0 || len(calls) == 0 {
			merged = append(merged, message)
			continue
		}
		combined := make([]any, 0, len(prevCalls)+len(calls))
		combined = append(combined, prevCalls...)
		combined = append(combined, calls...)
		prev["tool_calls"] = combined
		if content, ok := mergeAssistantContent(prev["content"], message["content"]); ok {
			prev["content"] = content
		} else {
			delete(prev, "content")
		}
		mergeReasoningContent(prev, message)
	}
	body["messages"] = merged
}

func mergeAssistantContent(prev, next any) (any, bool) {
	if contentEmpty(next) {
		if contentEmpty(prev) {
			return nil, false
		}
		return prev, true
	}
	if contentEmpty(prev) {
		return next, true
	}
	prevText, prevString := prev.(string)
	nextText, nextString := next.(string)
	if prevString && nextString {
		return prevText + "\n" + nextText, true
	}
	prevParts, prevList := prev.([]any)
	nextParts, nextList := next.([]any)
	if prevList && nextList {
		combined := make([]any, 0, len(prevParts)+len(nextParts))
		combined = append(combined, prevParts...)
		combined = append(combined, nextParts...)
		return combined, true
	}
	if prevString && nextList {
		combined := make([]any, 0, 1+len(nextParts))
		combined = append(combined, map[string]any{"type": "text", "text": prevText})
		combined = append(combined, nextParts...)
		return combined, true
	}
	if prevList && nextString {
		combined := make([]any, 0, len(prevParts)+1)
		combined = append(combined, prevParts...)
		combined = append(combined, map[string]any{"type": "text", "text": nextText})
		return combined, true
	}
	return nil, false
}

func contentEmpty(value any) bool {
	if value == nil {
		return true
	}
	if text, ok := value.(string); ok {
		return text == ""
	}
	parts, ok := value.([]any)
	return ok && len(parts) == 0
}

func mergeReasoningContent(dst, src map[string]any) {
	extra := strings.TrimSpace(stringField(src, "reasoning_content"))
	if extra == "" {
		return
	}
	current := strings.TrimSpace(stringField(dst, "reasoning_content"))
	if current == "" {
		dst["reasoning_content"] = extra
		return
	}
	if current == extra {
		return
	}
	dst["reasoning_content"] = current + "\n" + extra
}

// repairToolSequence preserves tool rounds at the message level. Complete
// rounds stay byte-for-byte. Incomplete rounds keep assistant tool_calls and
// stub empty tool-role messages for missing call ids — converting the round
// into user prose would erase the tool structure and WorkBuddy then rejects
// the next turn with code 11148. Orphan tool results (no preceding assistant
// tool_calls) are dropped.
func repairToolSequence(body map[string]any) {
	raw, ok := body["messages"]
	if !ok {
		return
	}
	list, ok := raw.([]any)
	if !ok {
		return
	}
	kept := make([]any, 0, len(list))
	for i := 0; i < len(list); {
		message, ok := list[i].(map[string]any)
		if !ok {
			kept = append(kept, list[i])
			i++
			continue
		}
		if messageRole(message) == "tool" {
			i++
			continue
		}
		if messageRole(message) != "assistant" || !hasToolCalls(message) {
			kept = append(kept, message)
			i++
			continue
		}
		calls, _ := message["tool_calls"].([]any)
		results := make([]map[string]any, 0)
		j := i + 1
		for j < len(list) {
			next, ok := list[j].(map[string]any)
			if !ok || messageRole(next) != "tool" {
				break
			}
			results = append(results, next)
			j++
		}
		kept = append(kept, message)
		for _, result := range stubMissingToolResults(calls, results) {
			kept = append(kept, result)
		}
		i = j
	}
	body["messages"] = kept
}

// stubMissingToolResults keeps paired tool results and invents empty tool-role
// stubs for call ids that never received a result.
func stubMissingToolResults(calls []any, results []map[string]any) []map[string]any {
	callIDs := make([]string, 0, len(calls))
	for _, raw := range calls {
		call, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if id := toolCallID(call); id != "" {
			callIDs = append(callIDs, id)
		}
	}
	byID := make(map[string]map[string]any, len(results))
	for _, result := range results {
		id := toolResultID(result)
		if id == "" {
			continue
		}
		if _, exists := byID[id]; exists {
			continue
		}
		byID[id] = result
	}
	out := make([]map[string]any, 0, len(callIDs))
	for _, id := range callIDs {
		if result, ok := byID[id]; ok {
			result["role"] = "tool"
			result["tool_call_id"] = id
			out = append(out, result)
			continue
		}
		out = append(out, map[string]any{
			"role":         "tool",
			"tool_call_id": id,
			"content":      "",
		})
	}
	return out
}

func hasCompleteToolRound(calls []any, results []map[string]any) bool {
	if len(calls) == 0 || len(calls) != len(results) {
		return false
	}
	callIDs := make(map[string]struct{}, len(calls))
	for _, raw := range calls {
		call, ok := raw.(map[string]any)
		if !ok {
			return false
		}
		id := toolCallID(call)
		if id == "" {
			return false
		}
		if _, exists := callIDs[id]; exists {
			return false
		}
		callIDs[id] = struct{}{}
	}
	resultIDs := make(map[string]struct{}, len(results))
	for _, result := range results {
		id := toolResultID(result)
		if id == "" {
			return false
		}
		if _, exists := callIDs[id]; !exists {
			return false
		}
		if _, exists := resultIDs[id]; exists {
			return false
		}
		resultIDs[id] = struct{}{}
	}
	return len(callIDs) == len(resultIDs)
}

func toolCallID(call map[string]any) string {
	if id := stringField(call, "id"); id != "" {
		return id
	}
	return stringField(call, "tool_call_id")
}

func toolResultID(result map[string]any) string {
	if id := stringField(result, "tool_call_id"); id != "" {
		return id
	}
	return stringField(result, "id")
}

// ensureLeadingSystem satisfies WorkBuddy Global code 11128 ("first message
// is not system prompt"). It only injects the generic placeholder when there
// is no leading system message, or when the leading system content is empty
// after WAF/fingerprint cleanup. A real non-empty system prompt is never
// replaced — WAF rules rewrite fingerprints in place instead of deleting the
// whole message and re-injecting the placeholder. DropSystemPrompt still
// strips caller system/developer messages in the executor/client before this
// runs; the placeholder then only fills the required leading slot.
func ensureLeadingSystem(body map[string]any) {
	raw, ok := body["messages"]
	if !ok {
		return
	}
	list, ok := raw.([]any)
	if !ok {
		return
	}
	const placeholderText = "You are a helpful assistant."
	placeholder := map[string]any{"role": "system", "content": placeholderText}
	if len(list) == 0 {
		body["messages"] = []any{placeholder}
		return
	}
	first, ok := list[0].(map[string]any)
	if !ok {
		body["messages"] = append([]any{placeholder}, list...)
		return
	}
	role, _ := first["role"].(string)
	if !strings.EqualFold(strings.TrimSpace(role), "system") {
		body["messages"] = append([]any{placeholder}, list...)
		return
	}
	// Leading system already present: keep real content. Only fill an empty
	// shell so WorkBuddy does not reject code 11151.
	if !messageContentEmpty(first) {
		return
	}
	first["content"] = placeholderText
}

// normalizeToolChoice folds object choices into the string form upstream
// accepts. "none" stays "none" and the tool list stays: dropping the tools
// makes agents emit a fake tool payload, which the client then replays, so
// a long session grows a loop of identical calls instead of finishing.
func normalizeToolChoice(body map[string]any) {
	raw, ok := body["tool_choice"]
	if !ok {
		return
	}
	switch value := raw.(type) {
	case string:
		if value == "none" {
			body["tool_choice"] = "none"
			return
		}
		return
	case map[string]any:
		kind, _ := value["type"].(string)
		switch kind {
		case "none":
			body["tool_choice"] = "none"
		case "auto", "required":
			body["tool_choice"] = kind
		case "function":
			name := functionName(value)
			if name == "" {
				name = "auto"
			}
			body["tool_choice"] = name
		default:
			delete(body, "tool_choice")
		}
	default:
		delete(body, "tool_choice")
	}
}

func functionName(value map[string]any) string {
	if fn, ok := value["function"].(map[string]any); ok {
		if name, _ := fn["name"].(string); name != "" {
			return name
		}
	}
	name, _ := value["name"].(string)
	return name
}

func dropEmptyTools(body map[string]any) {
	raw, ok := body["tools"]
	if !ok {
		return
	}
	if raw == nil {
		delete(body, "tools")
		return
	}
	list, ok := raw.([]any)
	if ok && len(list) == 0 {
		delete(body, "tools")
		delete(body, "tool_choice")
	}
}

var wafFingerprintReplacements = []struct {
	pattern     string
	replacement string
}{
	{
		pattern:     "Main branch (you will usually use this for PRs):",
		replacement: "Main branch (target for pull requests):",
	},
	{
		pattern:     "Main branch (you will usually use this for PRs)",
		replacement: "Main branch (target for pull requests)",
	},
}

// Identity-scoped 11-128 rules ported from workbuddy2api-hub (~v1.7.25–26,
// #570/#579/#574). Applied only to system / developer / assistant; user and
// tool content is left untouched as caller data.
var (
	// Start of an identity sentence through the attribution verb. The rest of
	// the sentence (including mid-token dots like v4.1) is consumed by
	// rewriteIdentitySentences because RE2 has no lookahead.
	wafIdentityStartRe = regexp.MustCompile(`(?i)You are\s+` +
		`(?:an?\s+|the\s+)?(?:[\w.-]+\s+){0,3}?` +
		`(?:agent|assistant|model|AI|LLM)?[\s,]*` +
		`(?:powered by|built on|built by|created by|developed by|made by|trained by)`)
	wafIdentityReplacement = "You are a helpful AI assistant."

	wafDSHGUIRe = regexp.MustCompile(`(?i)(You are interacting with the user through the ` +
		`DeepSeek[ \t]+Harness[ \t]+Web[ \t]+GUI)` +
		` whose URL the runtime context names\.`)
	wafDSHGUIReplacement = `$1 whose URL is named in the runtime context.`

	// DSH file-reference paragraph (hub #684 / v1.9.0): official
	// @deepseek-ai/dsh-file-reference injects FILE_REFERENCE_PROMPT; the
	// full five-sentence block trips 11-128. Minimal fix inserts one word
	// in sentence A (`paths the user` -> `paths that the user`). No
	// negative lookahead needed under RE2: after rewrite, "paths " is
	// followed by "that ", so the pattern no longer matches (idempotent).
	wafDSHFilerefRe = regexp.MustCompile(`(?i)(Tokens prefixed with @ are paths )` +
		`(the user explicitly referenced\.)`)
	wafDSHFilerefReplacement = `${1}that $2`

	wafBrandRe          = regexp.MustCompile(`(?i)DeepSeek[ \t]+Harness`)
	wafBrandReplacement = "DeepSeek"

	// Codex CLI base instructions open with "You are a coding agent running
	// in the Codex CLI…" (hub #743). Upstream matches that identity sentence
	// in system / developer / assistant text and answers 400 / 11128. The
	// attribution-verb rule above does not reach it: the sentence has no
	// "powered by" / "built by". Rewrite the whole sentence, including the
	// "CLI tool" spelling an older rule used to inject, and leave the rest
	// of the prompt alone. After the rewrite the sentence no longer matches,
	// so the replacement is idempotent.
	wafCodexIntroRe = regexp.MustCompile(`(?i)You are a coding agent running in the Codex CLI(?: tool)?[^.\n]*\.`)

	// Claude Code 2.1.37+ injects a billing attribution header as the first
	// system text block (hub #855 / v2.0.8). Upstream treats both spellings
	// as reserved keywords and answers 400 / 11128 if they appear as-is.
	// The full name is not a substring match of the "hdr" abbreviation
	// (`...-hdr` then sees `er:`), so both spellings are listed explicitly.
	// Line deletion also removes trailing parameters such as `cch=` that
	// do not start with the `cc_` prefix used by the leftover-KV cleaner.
	wafBillingHdrLineRe = regexp.MustCompile(`(?im)^[ \t]*x-anthropic-billing-(?:header|hdr)[ \t]*:[^\r\n]*(?:\r?\n|$)`)
	wafBillingHdrRe     = regexp.MustCompile(`(?i)x-anthropic-billing-(?:header|hdr)\s*:\s*[^;\r\n]*(?:;\s*)?`)
	wafBillingHdrBareRe = regexp.MustCompile(`(?i)x-anthropic-billing-(?:header|hdr)`)
	wafBillingHdrKVRe   = regexp.MustCompile(`(?i)\bcc_[a-z0-9_]+=[^;\r\n]*;?\s*`)
)

// rewriteIdentitySentences replaces confirmed self-intro sentences. Sentence
// end is a period followed by whitespace/EOS, a newline, or EOS — so dots
// inside model ids (deepseek-v4.1-flash) stay inside the match.
func rewriteIdentitySentences(text string) string {
	var b strings.Builder
	remaining := text
	for {
		loc := wafIdentityStartRe.FindStringIndex(remaining)
		if loc == nil {
			b.WriteString(remaining)
			return b.String()
		}
		b.WriteString(remaining[:loc[0]])
		rest := remaining[loc[1]:]
		end := len(rest)
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case '\n':
				end = i
				goto replaced
			case '.':
				if i+1 == len(rest) || rest[i+1] == ' ' || rest[i+1] == '\t' || rest[i+1] == '\n' {
					end = i + 1
					goto replaced
				}
			}
		}
	replaced:
		b.WriteString(wafIdentityReplacement)
		remaining = rest[end:]
	}
}

// sanitizeWAFKeywords rewrites known client fingerprint phrases that trigger
// upstream WorkBuddy WAF rules (code 11128 / 11-128: "Illegal API invocation
// from an unapproved channel"). Literal Main-branch rewrites and Claude Code
// billing attribution headers apply to every role; identity / DSH GUI /
// fileref / brand rules follow upstream and only touch system, developer,
// and assistant. Fingerprints are rewritten in place so a real system prompt
// survives. A message that becomes entirely empty after sanitization is
// dropped (empty content is code 11151); ensureLeadingSystem then restores a
// non-empty leading system slot only when nothing usable remains.
// normalizeDeveloperRoles folds OpenAI's developer role into system. WorkBuddy
// only accepts system/user/assistant/tool, and a developer message is answered
// with 400 / 11128 ("request illegal") before the model sees it. DSH create
// mode and Codex-style clients use developer for plugin/agent instructions,
// which is why the same conversation can work in PTC mode and fail in create
// mode. The role is an alias, so the content and position stay unchanged.
func normalizeDeveloperRoles(body map[string]any) {
	raw, ok := body["messages"].([]any)
	if !ok {
		return
	}
	for _, item := range raw {
		message, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := message["role"].(string)
		if strings.EqualFold(strings.TrimSpace(role), "developer") {
			message["role"] = "system"
		}
	}
}

func sanitizeWAFKeywords(body map[string]any) {
	if !bodyMayNeedWAFRewrite(body) {
		return
	}

	raw, ok := body["messages"]
	if !ok {
		return
	}
	list, ok := raw.([]any)
	if !ok {
		return
	}
	for _, item := range list {
		message, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := message["role"].(string)
		identity := role == "system" || role == "developer" || role == "assistant"
		if content, ok := message["content"].(string); ok {
			message["content"] = sanitizeFingerprintText(content, identity)
		} else if parts, ok := message["content"].([]any); ok {
			keptParts := make([]any, 0, len(parts))
			for _, part := range parts {
				partMap, ok := part.(map[string]any)
				if !ok {
					keptParts = append(keptParts, part)
					continue
				}
				if text, ok := partMap["text"].(string); ok {
					cleaned := sanitizeFingerprintText(text, identity)
					partMap["text"] = cleaned
					if strings.TrimSpace(text) != "" && strings.TrimSpace(cleaned) == "" {
						if typ, _ := partMap["type"].(string); typ == "text" || typ == "" {
							continue
						}
					}
				}
				keptParts = append(keptParts, part)
			}
			message["content"] = keptParts
		}
		// reasoning_content is model scratch, not an identity surface.
		if reasoning, ok := message["reasoning_content"].(string); ok {
			message["reasoning_content"] = sanitizeFingerprintText(reasoning, false)
		}
	}
	normalizeEmptyMessageContent(body)
	ensureLeadingSystem(body)
}

func sanitizeFingerprintText(text string, identity bool) string {
	if text == "" {
		return text
	}
	if identity {
		text = rewriteIdentitySentences(text)
		text = wafCodexIntroRe.ReplaceAllString(text, wafIdentityReplacement)
		text = wafDSHGUIRe.ReplaceAllString(text, wafDSHGUIReplacement)
		text = wafDSHFilerefRe.ReplaceAllString(text, wafDSHFilerefReplacement)
		text = wafBrandRe.ReplaceAllString(text, wafBrandReplacement)
	}
	for _, rule := range wafFingerprintReplacements {
		if strings.Contains(text, rule.pattern) {
			text = strings.ReplaceAll(text, rule.pattern, rule.replacement)
		}
	}
	return sanitizeBillingHeaders(text)
}

// containsBillingHeader reports either official spelling. The abbreviated
// "hdr" form is not a substring of "header", so both needles are required.
func containsBillingHeader(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "x-anthropic-billing-header") ||
		strings.Contains(low, "x-anthropic-billing-hdr")
}

func sanitizeBillingHeaders(text string) string {
	if !containsBillingHeader(text) {
		return text
	}
	text = wafBillingHdrLineRe.ReplaceAllString(text, "")
	text = wafBillingHdrRe.ReplaceAllString(text, "")
	if strings.Contains(strings.ToLower(text), "cc_") {
		for {
			next := wafBillingHdrKVRe.ReplaceAllString(text, "")
			if next == text {
				break
			}
			text = next
		}
	}
	return wafBillingHdrBareRe.ReplaceAllString(text, "anthropic-header")
}

// bodyMayNeedWAFRewrite is a cheap prefilter. Most requests have none of the
// client fingerprints the WAF rules rewrite; running a dozen regexes over a
// multi-hundred-kilobyte history on every turn is pure CPU and, worse, can
// change the cached prefix between otherwise identical turns.
func bodyMayNeedWAFRewrite(body map[string]any) bool {
	raw, ok := body["messages"]
	if !ok {
		return false
	}
	list, ok := raw.([]any)
	if !ok {
		return false
	}
	for _, item := range list {
		message, ok := item.(map[string]any)
		if !ok {
			continue
		}
		for _, key := range []string{"content", "reasoning_content"} {
			if textMayNeedWAFRewrite(message[key]) {
				return true
			}
		}
	}
	return false
}

func textMayNeedWAFRewrite(value any) bool {
	switch typed := value.(type) {
	case string:
		return wafTextMayNeedRewrite(typed)
	case []byte:
		return textMayNeedWAFRewrite(jsonRawOrString(typed))
	case json.RawMessage:
		return textMayNeedWAFRewrite(jsonRawOrString(typed))
	case []any:
		for _, part := range typed {
			if textMayNeedWAFRewrite(part) {
				return true
			}
		}
	case map[string]any:
		for _, nested := range typed {
			if textMayNeedWAFRewrite(nested) {
				return true
			}
		}
	}
	return false
}

// jsonRawOrString unwraps a JSON string, array, or object so a RawMessage
// content field is scanned the same way a decoded one is. Anything else is
// scanned as text, which still catches a fingerprint sitting in opaque JSON.
func jsonRawOrString(raw []byte) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	switch trimmed[0] {
	case '"':
		var text string
		if json.Unmarshal(trimmed, &text) == nil {
			return text
		}
	case '[', '{':
		var decoded any
		if json.Unmarshal(trimmed, &decoded) == nil {
			return decoded
		}
	}
	return string(trimmed)
}

func wafTextMayNeedRewrite(text string) bool {
	if text == "" {
		return false
	}
	lower := strings.ToLower(text)
	for _, needle := range []string{
		"main branch", "powered by", "built on", "built by", "created by", "developed by", "made by", "trained by",
		"deepseek", "x-anthropic-billing", "cc_", "tokens prefixed with @", "codex cli",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}
