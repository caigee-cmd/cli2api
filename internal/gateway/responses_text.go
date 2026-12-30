package gateway

import (
	"encoding/json"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/core/stream"
)

type responsesTextPart struct {
	ItemID       string `json:"item_id"`
	OutputIndex  int    `json:"output_index"`
	ContentIndex int    `json:"content_index"`
}

type responsesTextDelta struct {
	responsesTextPart
	Delta *string `json:"delta"`
}

type heldResponsesText struct {
	part     responsesTextPart
	lines    []string
	payload  string
	original string
	visible  string
}

// responsesTextRelay preserves event sequence numbers and extension members
// while a possible empty thinking prefix spans several text deltas.
type responsesTextRelay struct {
	parts map[responsesTextPart]*stream.EmptyThinkingPrefix
	held  *heldResponsesText
}

type responsesFrameWriter func(lines []string, payload string, isTextDelta bool) error

func (r *responsesTextRelay) write(lines []string, payload, kind string, emit responsesFrameWriter) error {
	var chunk responsesTextDelta
	isText := kind == "response.output_text.delta" && json.Unmarshal([]byte(payload), &chunk) == nil && chunk.Delta != nil
	if r.held != nil && payload != "" {
		if err := r.flushHeld(isText && r.held.part == chunk.responsesTextPart, emit); err != nil {
			return err
		}
	}
	if !isText {
		rewritten := rewriteResponsesSnapshot(payload, kind)
		if rewritten != payload {
			lines = replaceResponsesFrameData(lines, rewritten)
		}
		return emit(lines, rewritten, false)
	}
	part := chunk.responsesTextPart
	prefix := r.parts[part]
	if prefix == nil {
		prefix = &stream.EmptyThinkingPrefix{}
		if r.parts == nil {
			r.parts = make(map[responsesTextPart]*stream.EmptyThinkingPrefix)
		}
		r.parts[part] = prefix
	}
	original := *chunk.Delta
	visible := prefix.WriteText(original)
	if prefix.Pending() && len(payload) <= maxHeldResponsesTextFrame {
		r.held = &heldResponsesText{part, append([]string(nil), lines...), payload, original, visible}
		return nil
	}
	if prefix.Pending() {
		visible += prefix.Finish()
	}
	return emitResponsesText(lines, payload, original, visible, emit)
}

// Do not retain a large frame while waiting for a few bytes of possible markup.
const maxHeldResponsesTextFrame = 16 << 10

func (r *responsesTextRelay) flushHeld(continues bool, emit responsesFrameWriter) error {
	held := r.held
	if held == nil {
		return nil
	}
	r.held = nil
	if !continues {
		held.visible += r.parts[held.part].Finish()
	}
	return emitResponsesText(held.lines, held.payload, held.original, held.visible, emit)
}

func emitResponsesText(lines []string, payload, original, visible string, emit responsesFrameWriter) error {
	if visible == original {
		return emit(lines, payload, strings.TrimSpace(visible) != "")
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &object); err != nil {
		return err
	}
	object["delta"], _ = json.Marshal(visible)
	body, err := json.Marshal(object)
	if err != nil {
		return err
	}
	payload = string(body)
	return emit(replaceResponsesFrameData(lines, payload), payload, strings.TrimSpace(visible) != "")
}

func replaceResponsesFrameData(lines []string, payload string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if line != "data" && !strings.HasPrefix(line, "data:") {
			out = append(out, line)
		}
	}
	return append(out, "data: "+payload)
}

// The terminal response, the completed output item and the completed content
// part each carry their own copy of the visible text.
func rewriteResponsesSnapshot(payload, kind string) string {
	switch kind {
	case "response.output_text.done", "response.content_part.added", "response.content_part.done",
		"response.output_item.added", "response.output_item.done", "response.completed", "response.incomplete":
	default:
		return payload
	}
	if !mightContainTextMarkup(payload) {
		return payload
	}
	decoder := json.NewDecoder(strings.NewReader(payload))
	decoder.UseNumber()
	var event map[string]any
	if decoder.Decode(&event) != nil {
		return payload
	}
	var changed bool
	switch kind {
	case "response.output_text.done":
		changed = cleanResponsesText(event)
	case "response.content_part.added", "response.content_part.done":
		part, _ := event["part"].(map[string]any)
		changed = part["type"] == "output_text" && cleanResponsesText(part)
	case "response.output_item.added", "response.output_item.done":
		changed = cleanResponsesMessage(event["item"])
	case "response.completed", "response.incomplete":
		response, _ := event["response"].(map[string]any)
		changed = cleanResponsesOutput(response)
	}
	if !changed {
		return payload
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		return payload
	}
	return string(encoded)
}

func mightContainTextMarkup(payload string) bool {
	return strings.Contains(payload, "<") || strings.Contains(payload, "\\u003c") || strings.Contains(payload, "\\u003C")
}

func cleanResponsesOutput(response map[string]any) bool {
	output, _ := response["output"].([]any)
	changed := false
	for _, item := range output {
		if cleanResponsesMessage(item) {
			changed = true
		}
	}
	return changed
}

func cleanResponsesMessage(item any) bool {
	message, _ := item.(map[string]any)
	if message["type"] != "message" {
		return false
	}
	content, _ := message["content"].([]any)
	changed := false
	for _, value := range content {
		part, _ := value.(map[string]any)
		if part["type"] == "output_text" && cleanResponsesText(part) {
			changed = true
		}
	}
	return changed
}

func cleanResponsesText(part map[string]any) bool {
	text, _ := part["text"].(string)
	cleaned := stream.StripEmptyThinkingPrefix(text)
	if cleaned == text {
		return false
	}
	part["text"] = cleaned
	return true
}
