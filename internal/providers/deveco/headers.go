package deveco

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// devecoHeaders is the DevEco-required header set for one chat turn.
type turnIdentity struct {
	sessionID string // Session-Id, <= 32 chars, ses_ prefix
	chatID    string // Chat-Id, 32 hex
	taskID    string // x-deveco-task, msg_ + 26 hex, fresh per turn
}

// sessionIdentityFor derives the Session-Id and Chat-Id from the gateway
// session key and the account uid. Same (uid, session) -> same ids; different
// accounts never share them.
func sessionIdentityFor(uid, session string) (sessionID, chatID string) {
	session = strings.TrimSpace(session)
	uid = strings.TrimSpace(uid)
	if session == "" {
		return randomID("ses_", 24), randomHex(16)
	}
	if uid == "" {
		uid = "deveco"
	}
	sum := sha256.Sum256([]byte("deveco-session|" + uid + "|" + session))
	sessionID = "ses_" + hex.EncodeToString(sum[:12])
	chatSum := sha256.Sum256([]byte("deveco-chat|" + uid + "|" + session))
	chatID = hex.EncodeToString(chatSum[:16])
	return sessionID, chatID
}

// newTaskID mints a fresh per-turn x-deveco-task.
func newTaskID() string { return "msg_" + randomHex(13) }

// projectIDFor is the stable per-account 40-hex project id. DEVECO_PROJECT_ID
// overrides it (same spelling as the reference implementation).
func projectIDFor(uid, accountID string) string {
	if configured := strings.TrimSpace(os.Getenv("DEVECO_PROJECT_ID")); configured != "" {
		return configured
	}
	seed := strings.TrimSpace(uid)
	if seed == "" {
		seed = strings.TrimSpace(accountID)
	}
	sum := sha1.Sum([]byte("deveco-project|" + seed))
	return hex.EncodeToString(sum[:])
}

func randomHex(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func randomID(prefix string, hexLen int) string {
	return prefix + randomHex(hexLen)
}

// normalizeClientLanguage maps a client language hint onto the DevEco enum:
// zh* (and cn) -> cn, anything else -> en.
func normalizeClientLanguage(value string) string {
	tag := strings.ToLower(strings.TrimSpace(value))
	if tag == "" {
		return "en"
	}
	if tag == "cn" || strings.HasPrefix(tag, "zh") {
		return "cn"
	}
	return "en"
}

// applyDevecoHeaders sets the full DevEco header set on a chat request.
func applyDevecoHeaders(h http.Header, accessToken string, id turnIdentity, uid, accountID string) {
	h.Set("Authorization", "Bearer "+accessToken)
	h.Set("Content-Type", "application/json")
	h.Set("lang", normalizeClientLanguage(clientLanguageHint))
	h.Set("Chat-Id", id.chatID)
	h.Set("Session-Id", id.sessionID)
	h.Set("x-deveco-session", id.sessionID)
	h.Set("x-deveco-task", id.taskID)
	h.Set("x-deveco-agent", encodeAgentName(clientAgentHint))
	h.Set("x-deveco-client", "deveco-code@"+clientVersion)
	h.Set("x-deveco-project", projectIDFor(uid, accountID))
	h.Set("User-Agent", "deveco/"+clientVersion)
	h.Set("X-DevEco-Improvement-Enabled", "false")
	if parent := strings.TrimSpace(clientParentSessionHint); parent != "" {
		h.Set("x-deveco-parent-session", normalizeAffinityID(parent))
	}
}

// The inbound request headers the reference implementation reads. The cli2api
// gateway does not forward them, so the hints are package vars (tests can set
// them; production keeps the defaults).
var (
	clientLanguageHint      string
	clientAgentHint         = "build"
	clientParentSessionHint string
)

func encodeAgentName(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "build"
	}
	// Percent-encode once; decode first so an already-encoded value is not
	// encoded twice.
	decoded := value
	for i := 0; i < 2; i++ {
		if unescaped, err := unescape(value); err == nil {
			decoded = unescaped
		}
	}
	return percentEncode(decoded)
}

func unescape(value string) (string, error) { return urlUnescape(value) }

func urlUnescape(value string) (string, error) {
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] == '%' && i+2 < len(value) {
			hi, ok1 := fromHex(value[i+1])
			lo, ok2 := fromHex(value[i+2])
			if ok1 && ok2 {
				out.WriteByte(hi<<4 | lo)
				i += 2
				continue
			}
		}
		out.WriteByte(value[i])
	}
	return out.String(), nil
}

func fromHex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func percentEncode(value string) string {
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			out.WriteByte(c)
			continue
		}
		out.WriteByte('%')
		out.WriteByte(upperHex(c >> 4))
		out.WriteByte(upperHex(c & 0x0f))
	}
	return out.String()
}

func upperHex(n byte) byte {
	if n < 10 {
		return '0' + n
	}
	return 'A' + (n - 10)
}

// normalizeAffinityID applies the gateway's affinity rule: a UUID loses its
// hyphens, and anything over 32 characters is hashed deterministically.
func normalizeAffinityID(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	if isUUID(trimmed) {
		return strings.ToLower(strings.ReplaceAll(trimmed, "-", ""))
	}
	if len(trimmed) <= 32 {
		return trimmed
	}
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:16])
}

func isUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, c := range value {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return false
			}
		}
	}
	return true
}

// conversationKeyFrom returns the gateway session key the executor attached.
func conversationKeyFrom(ctx context.Context) string {
	return providers.ConversationFromContext(ctx)
}
