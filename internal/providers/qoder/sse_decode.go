package qoder

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/stream"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/providers/qoder/qauth"
)

// cosyPayload is the typed OpenAI-shaped Cosy SSE body after any outer
// {body: "..."} envelope is unwrapped. Hot-path deltas avoid map[string]any.
type cosyPayload struct {
	Model   string          `json:"model"`
	Code    any             `json:"code"`
	Message string          `json:"message"`
	Error   json.RawMessage `json:"error"`
	Usage   json.RawMessage `json:"usage"`
	Choices []cosyChoice    `json:"choices"`
}

type cosyChoice struct {
	FinishReason string    `json:"finish_reason"`
	Delta        *cosyPart `json:"delta"`
	Message      *cosyPart `json:"message"`
}

type cosyPart struct {
	Role             string          `json:"role"`
	Content          string          `json:"content"`
	ReasoningContent string          `json:"reasoning_content"`
	ToolCalls        json.RawMessage `json:"tool_calls"`
}

// unwrapCosyBytes peels a Cosy envelope whose "body" is a JSON string or object
// without building a map[string]any for the outer frame.
func unwrapCosyBytes(raw []byte) []byte {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' || !bytes.Contains(raw, []byte(`"body"`)) {
		return raw
	}
	var env struct {
		Body json.RawMessage `json:"body"`
	}
	if json.Unmarshal(raw, &env) != nil || len(env.Body) == 0 {
		return raw
	}
	body := bytes.TrimSpace(env.Body)
	if len(body) == 0 {
		return raw
	}
	switch body[0] {
	case '"':
		var nested string
		if json.Unmarshal(body, &nested) == nil {
			// Only a nested JSON object replaces the envelope. A non-JSON
			// (or non-object) body string must fall back to the envelope so
			// its own code/message/error still classify the frame, instead
			// of handing the decoder a payload it can only reject.
			if trimmed := strings.TrimSpace(nested); strings.HasPrefix(trimmed, "{") {
				return []byte(trimmed)
			}
		}
	case '{':
		return body
	}
	return raw
}

// cosyFrame decodes both Cosy wire shapes in a single JSON pass: the bare
// OpenAI-shaped payload (promoted fields) and the {"body": {...}} envelope
// whose body is an object. Only a body carried as a JSON *string* needs the
// second pass in unwrapCosyBytes, so the dominant heartbeat/delta shapes are
// scanned once instead of once per nesting level.
type cosyFrame struct {
	cosyPayload
	Body *cosyPayload `json:"body"`
}

func decodeCosyPayload(data string) (cosyPayload, bool) {
	raw := []byte(data)
	var frame cosyFrame
	if json.Unmarshal(raw, &frame) == nil {
		if frame.Body != nil {
			return *frame.Body, true
		}
		return frame.cosyPayload, true
	}
	// String-bodied envelope, or a shape the inline decode rejected. Peel the
	// envelope without a map[string]any and decode the inner document.
	var payload cosyPayload
	if json.Unmarshal(unwrapCosyBytes(raw), &payload) != nil {
		return cosyPayload{}, false
	}
	return payload, true
}

func walkUpstreamCosy(r io.Reader, fn func(cosyPayload) error) error {
	scanner, release := stream.NewScanner(r, 4<<20)
	defer release()
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") || !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			return nil
		}
		if data == "" {
			continue
		}
		payload, ok := decodeCosyPayload(data)
		if !ok {
			continue
		}
		if err := fn(payload); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func frameFromCosy(payload cosyPayload, toolSlots *toolCallAccumulator) upstreamFrame {
	var frame upstreamFrame
	if busy := busyFromCosy(payload); busy != nil {
		busyErrorToFrame(&frame, busy)
	} else if errText, status, kind := upstreamErrorRaw(payload.Error); errText != "" {
		frame.errText = errText
		frame.errStatus = status
		frame.errKind = kind
	}
	if len(payload.Usage) > 0 && string(payload.Usage) != "null" {
		frame.usage = append(json.RawMessage(nil), payload.Usage...)
	}
	if len(payload.Choices) == 0 {
		return frame
	}
	choice := payload.Choices[0]
	if choice.FinishReason != "" {
		frame.finish = choice.FinishReason
	}
	part := choice.Delta
	if part == nil {
		part = choice.Message
	}
	if part == nil {
		return frame
	}
	frame.content = part.Content
	frame.reasoning = part.ReasoningContent
	if len(part.ToolCalls) > 0 && string(part.ToolCalls) != "null" {
		var tools []any
		if json.Unmarshal(part.ToolCalls, &tools) != nil || len(tools) == 0 {
			// Empty tool_calls:[] must not become a tool event (#332).
			return frame
		}
		if toolSlots != nil {
			toolSlots.add(tools)
			if raw, err := json.Marshal(tools); err == nil {
				frame.tools = raw
			} else {
				frame.tools = append(json.RawMessage(nil), part.ToolCalls...)
			}
		} else {
			frame.tools = append(json.RawMessage(nil), part.ToolCalls...)
		}
	}
	return frame
}

func busyFromCosy(payload cosyPayload) *providers.Error {
	if codeString(payload.Code) == qauth.QoderBusyCode {
		return busyErrorFromMessage(strings.TrimSpace(payload.Message), time.Duration(0))
	}
	if message := strings.TrimSpace(payload.Message); message != "" {
		return busyErrorFromMessage(message, time.Duration(0))
	}
	return nil
}

func upstreamErrorRaw(raw json.RawMessage) (string, int, string) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", 0, ""
	}
	var errBody struct {
		Message string `json:"message"`
		Code    any    `json:"code"`
		Type    string `json:"type"`
	}
	_ = json.Unmarshal(raw, &errBody)
	message := strings.TrimSpace(errBody.Message)
	if message == "" {
		message = strings.TrimSpace(string(raw))
	}
	kind := accounts.KindUnavailable
	status := http.StatusBadGateway
	code := codeString(errBody.Code)
	if code == "insufficient_quota" || strings.Contains(strings.ToLower(message), "quota") {
		kind = accounts.KindQuota
		status = http.StatusTooManyRequests
	}
	return message, status, kind
}
