package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

type conversationContextKey struct{}

// WithConversationID records a client-supplied conversation/session id found
// in the decoded request. Headers win; body aliases are the compatibility path
// for clients that never send X-CLI2API-Session.
func WithConversationID(ctx context.Context, id string) context.Context {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 512 {
		return ctx
	}
	return context.WithValue(ctx, conversationContextKey{}, id)
}

func ConversationIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(conversationContextKey{}).(string)
	return strings.TrimSpace(id)
}

// conversationHeaders is ordered from most to least specific. X-CLI2API-Session
// is the gateway's own explicit override; X-Claude-Code-Session-Id is the
// harness header that survives compaction; Session-Id/Session_id are what Codex
// CLI sends (Go canonicalizes "session_id" to "Session_id").
var conversationHeaders = []string{
	"X-Http-Session-Id",
	"X-Session-Id", "X-Session-ID",
	"X-Session-Affinity",
	"X-Slot-Session-Id",
	"X-Task-ID", "X-Task-Id",
	"X-Conversation-Id", "X-Conversation-ID",
	"X-Thread-Id", "X-Thread-ID",
	"X-OpenCode-Session",
	"X-Merge-Thread-Id",
	"X-Client-Request-Id",
}

// sessionHeaderNames are the Codex CLI turn/thread headers. Codex sends both
// `session-id` (derived from the root agent session) and `thread-id` (the
// durable conversation thread); the thread id is the prompt-cache affinity
// anchor, so both are recognized before the generic harness header list.
var sessionHeaderNames = []string{
	"Session-Id", "Session_id",
	"Thread-Id", "Thread_id",
}

// conversationBodyKeys are the payload aliases for session identity. The list
// order is precedence: an explicit session beats prompt_cache_key, which beats
// legacy conversation/thread ids.
var conversationBodyKeys = []string{
	"session_id", "sessionId", "session-id",
	"prompt_cache_key", "promptCacheKey",
	"conversation_id", "conversationId", "conversation-id",
	"thread_id", "threadId",
	"task_id", "taskId",
	"chat_id", "chatId",
	"session",
}

// claudeCodeSessionSuffix matches the legacy Claude Code metadata.user_id
// shape "user_<hash>_account_<uuid>_session_<uuid>".
var claudeCodeSessionSuffix = regexp.MustCompile(`_session_([A-Za-z0-9-]+)$`)

// metadataNeedle marks a body that can carry the Claude Code metadata.user_id
// session. It is a quoted key form, so a description string that happens to
// contain the word cannot match.
var metadataNeedle = []byte(`"metadata"`)

// sessionBodyNeedles mark every other payload alias for session identity. A
// body without any of them cannot answer conversationIDFromRequest, so agent
// traffic driven by headers never pays for a full-body map decode.
var sessionBodyNeedles = [][]byte{
	[]byte(`"session`),
	[]byte(`"conversation`),
	[]byte(`"prompt_cache_key`),
	[]byte(`"promptCacheKey`),
	[]byte(`"thread`),
	[]byte(`"task`),
	[]byte(`"chat`),
}

func bodyMayCarrySessionID(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	for _, needle := range sessionBodyNeedles {
		if bytes.Contains(body, needle) {
			return true
		}
	}
	return false
}

// conversationIDFromRequest reads the conversation id without consuming the
// body. Callers pass the already-decoded bytes when available.
//
// Precedence follows the harnesses that actually send ids:
//  1. X-CLI2API-Session (gateway explicit override)
//  2. X-Claude-Code-Session-Id (Claude Code)
//  3. metadata.user_id session (Claude Code, survives history compaction)
//  4. Session-Id / Session_id (Codex CLI)
//  5. generic harness headers (OpenCode, Pi, Antigravity, ...)
//  6. payload aliases (session_id, prompt_cache_key, conversation, ...)
//
// The body map is decoded lazily: only bodies that can actually carry a session
// alias are parsed, so Codex and other header-driven clients skip a full-body
// map decode of a multi-hundred-kilobyte request.
func conversationIDFromRequest(r *http.Request, body []byte) string {
	if id := explicitConversationHeaderID(r); id != "" {
		return id
	}
	oversized := len(body) > 64<<20
	var top map[string]json.RawMessage
	if !oversized && len(body) > 0 && bytes.Contains(body, metadataNeedle) {
		_ = json.Unmarshal(body, &top)
	}
	if id := claudeCodeMetadataSessionID(top); id != "" {
		return id
	}
	if id := genericConversationHeaderID(r); id != "" {
		return id
	}
	if top == nil {
		if oversized || !bodyMayCarrySessionID(body) {
			return ""
		}
		_ = json.Unmarshal(body, &top)
	}
	return conversationIDFromMap(top)
}

// conversationIDFromMessages uses the aliases decoded by ParseMessagesEnvelope,
// so the Anthropic path does not decode the whole body a second time merely to
// recover session affinity.
func conversationIDFromMessages(r *http.Request, hints *translate.MessagesSessionHints) string {
	if id := explicitConversationHeaderID(r); id != "" {
		return id
	}
	if hints != nil {
		if id := claudeCodeMetadataRawSessionID(hints.Metadata); id != "" {
			return id
		}
	}
	if id := genericConversationHeaderID(r); id != "" {
		return id
	}
	if hints == nil {
		return ""
	}
	if id := conversationRawID(hints.Conversation); id != "" {
		return id
	}
	for _, candidate := range []string{
		hints.SessionID, hints.SessionIDCamel, hints.SessionIDDash,
		hints.PromptCacheKey, hints.PromptCacheCamel,
		hints.ConversationID, hints.ConversationCamel, hints.ConversationDash,
		hints.ThreadID, hints.ThreadIDCamel,
		hints.TaskID, hints.TaskIDCamel,
		hints.ChatID, hints.ChatIDCamel,
		hints.Session,
	} {
		if id := cleanID(candidate); id != "" {
			return id
		}
	}
	for _, raw := range []json.RawMessage{hints.Metadata, hints.Meta, hints.Context} {
		if id := nestedSessionAliasesID(raw); id != "" {
			return id
		}
	}
	return ""
}

func explicitConversationHeaderID(r *http.Request) string {
	if r == nil {
		return ""
	}
	if id := cleanID(r.Header.Get("X-CLI2API-Session")); id != "" {
		return id
	}
	return cleanID(r.Header.Get("X-Claude-Code-Session-Id"))
}

func genericConversationHeaderID(r *http.Request) string {
	if r == nil {
		return ""
	}
	for _, name := range sessionHeaderNames {
		if id := cleanID(r.Header.Get(name)); id != "" {
			return id
		}
	}
	for _, name := range conversationHeaders {
		if id := cleanID(r.Header.Get(name)); id != "" {
			return id
		}
	}
	return ""
}

func conversationIDFromMap(top map[string]json.RawMessage) string {
	if top == nil {
		return ""
	}
	if id := conversationRawID(top["conversation"]); id != "" {
		return id
	}
	for _, key := range conversationBodyKeys {
		if id, ok := stringField(top[key]); ok {
			return id
		}
	}
	for _, metaKey := range []string{"metadata", "meta", "context"} {
		if id := nestedSessionAliasesID(top[metaKey]); id != "" {
			return id
		}
	}
	return ""
}

func conversationRawID(raw json.RawMessage) string {
	if id, ok := stringField(raw); ok {
		return id
	}
	var conversation struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &conversation) == nil {
		return cleanID(conversation.ID)
	}
	return ""
}

func nestedSessionAliasesID(raw json.RawMessage) string {
	var values map[string]json.RawMessage
	if json.Unmarshal(raw, &values) != nil {
		return ""
	}
	for _, key := range conversationBodyKeys {
		if id, ok := stringField(values[key]); ok {
			return id
		}
	}
	return ""
}

// claudeCodeMetadataSessionID extracts the session id Claude Code embeds in
// metadata.user_id. Current builds send a JSON string carrying session_id;
// older builds use the "user_..._session_<uuid>" suffix shape. Without this
// the gateway falls back to a content fingerprint that changes on compaction
// and silently binds the continuation to a different account (cache miss).
func claudeCodeMetadataSessionID(top map[string]json.RawMessage) string {
	if top == nil {
		return ""
	}
	return claudeCodeMetadataRawSessionID(top["metadata"])
}

func claudeCodeMetadataRawSessionID(rawMeta json.RawMessage) string {
	if len(rawMeta) == 0 {
		return ""
	}
	var meta map[string]json.RawMessage
	if json.Unmarshal(rawMeta, &meta) != nil {
		return ""
	}
	var userID string
	if json.Unmarshal(meta["user_id"], &userID) != nil {
		return ""
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return ""
	}
	if strings.HasPrefix(userID, "{") {
		var payload struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal([]byte(userID), &payload) != nil {
			return ""
		}
		return cleanID(payload.SessionID)
	}
	if match := claudeCodeSessionSuffix.FindStringSubmatch(userID); len(match) == 2 {
		return cleanID(match[1])
	}
	return ""
}

func stringField(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	if id := cleanID(value); id != "" {
		return id, true
	}
	return "", false
}

func cleanID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 512 {
		return ""
	}
	return value
}

// readConversationBody consumes a bounded request body and returns the bytes
// so handlers can parse JSON and derive the conversation id. It is only used
// for the request body, never the upstream response stream.
//
// Read limit+1 bytes so an oversized body is still reported as too large (413)
// rather than being disguised as a truncated JSON error. JSON parsing belongs
// to the protocol ingress: decoding here only to discard the RawMessage copied
// the entire body again and changed which layer reported malformed input.
func readConversationBody(reader io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = maxChatRequestBytes
	}
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrInflatedBodyTooLarge
	}
	return data, nil
}
