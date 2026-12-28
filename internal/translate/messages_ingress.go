package translate

import "encoding/json"

// MessagesSessionHints holds only the top-level session aliases parsed from an
// Anthropic Messages body. It accompanies the wire request so the gateway can
// apply its header/body precedence without decoding the whole body again.
type MessagesSessionHints struct {
	SessionID         string `json:"session_id"`
	SessionIDCamel    string `json:"sessionId"`
	SessionIDDash     string `json:"session-id"`
	PromptCacheKey    string `json:"prompt_cache_key"`
	PromptCacheCamel  string `json:"promptCacheKey"`
	ConversationID    string `json:"conversation_id"`
	ConversationCamel string `json:"conversationId"`
	ConversationDash  string `json:"conversation-id"`
	ThreadID          string `json:"thread_id"`
	ThreadIDCamel     string `json:"threadId"`
	TaskID            string `json:"task_id"`
	TaskIDCamel       string `json:"taskId"`
	ChatID            string `json:"chat_id"`
	ChatIDCamel       string `json:"chatId"`
	Session           string `json:"session"`

	Conversation json.RawMessage `json:"conversation"`
	Metadata     json.RawMessage `json:"metadata"`
	Meta         json.RawMessage `json:"meta"`
	Context      json.RawMessage `json:"context"`
}

// MessagesEnvelope is one decoded Anthropic Messages request plus the session
// aliases that live alongside its wire fields.
type MessagesEnvelope struct {
	Request AnthropicMessagesRequest
	Session MessagesSessionHints
}

type messagesIngressWire struct {
	AnthropicMessagesRequest
	MessagesSessionHints
}

// ParseMessagesEnvelope decodes the wire request and session aliases together.
// Callers that need both must not decode the body once for each concern.
func ParseMessagesEnvelope(body []byte) (*MessagesEnvelope, error) {
	var wire messagesIngressWire
	if err := decodeWireJSON(body, &wire); err != nil {
		return nil, err
	}
	return &MessagesEnvelope{Request: wire.AnthropicMessagesRequest, Session: wire.MessagesSessionHints}, nil
}
