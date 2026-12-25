package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// rejectUnsupportedMediaRequest fails closed when an OpenAI/Anthropic request
// carries audio or video content. Media capability is not advertised by the
// gateway today, so accepting these parts would silently drop or misinterpret
// them. The returned error names the exact JSON path.
func rejectUnsupportedMediaRequest(raw []byte, protocol string) error {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil || top == nil {
		return nil
	}
	if err := rejectTopLevelMedia(top, protocol); err != nil {
		return err
	}
	switch protocol {
	case "chat":
		return scanMessageArray(top["messages"], "messages", "content")
	case "anthropic_messages":
		return scanMessageArray(top["messages"], "messages", "content")
	case "responses":
		return scanResponsesInput(top["input"])
	default:
		return nil
	}
}

func rejectTopLevelMedia(top map[string]json.RawMessage, protocol string) error {
	for _, key := range []string{"audio", "video", "audio_url", "video_url", "audio_input", "video_input", "audio_output", "video_output", "audioConfig", "audio_config", "videoConfig", "video_config"} {
		if value, ok := top[key]; ok && !isJSONNull(value) {
			return NewFieldCapabilityUnsupportedError(key, mediaCapabilityFromKey(key), http.StatusBadRequest)
		}
	}
	for _, key := range []string{"modalities", "response_modalities", "responseModalities"} {
		if value, ok := top[key]; ok && !isJSONNull(value) {
			if err := rejectMediaModalities(value, key); err != nil {
				return err
			}
		}
	}
	_ = protocol
	return nil
}

func rejectMediaModalities(raw json.RawMessage, field string) error {
	var modalities []string
	if json.Unmarshal(raw, &modalities) != nil {
		return nil
	}
	for i, modality := range modalities {
		switch strings.ToLower(strings.TrimSpace(modality)) {
		case "audio", "video":
			return NewFieldCapabilityUnsupportedError(fmt.Sprintf("%s[%d]", field, i), strings.ToLower(strings.TrimSpace(modality)), http.StatusBadRequest)
		}
	}
	return nil
}

func scanMessageArray(raw json.RawMessage, arrayField, contentField string) error {
	var messages []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &messages) != nil {
		return nil
	}
	for i, messageRaw := range messages {
		var message map[string]json.RawMessage
		if json.Unmarshal(messageRaw, &message) != nil {
			continue
		}
		if err := rejectMediaPartMap(fmt.Sprintf("%s[%d]", arrayField, i), message); err != nil {
			return err
		}
		if content, ok := message[contentField]; ok {
			if err := scanContentParts(content, fmt.Sprintf("%s[%d].%s", arrayField, i, contentField)); err != nil {
				return err
			}
		}
	}
	return nil
}

func scanResponsesInput(raw json.RawMessage) error {
	var items []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &items) != nil {
		return nil
	}
	for i, itemRaw := range items {
		var item map[string]json.RawMessage
		if json.Unmarshal(itemRaw, &item) != nil {
			continue
		}
		field := fmt.Sprintf("input[%d]", i)
		if err := rejectMediaPartMap(field, item); err != nil {
			return err
		}
		if content, ok := item["content"]; ok {
			if err := scanContentParts(content, field+".content"); err != nil {
				return err
			}
		}
	}
	return nil
}

func scanContentParts(raw json.RawMessage, field string) error {
	var parts []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &parts) != nil {
		return nil
	}
	for i, partRaw := range parts {
		var part map[string]json.RawMessage
		if json.Unmarshal(partRaw, &part) != nil {
			continue
		}
		if err := rejectMediaPartMap(fmt.Sprintf("%s[%d]", field, i), part); err != nil {
			return err
		}
	}
	return nil
}

func rejectMediaPartMap(field string, value map[string]json.RawMessage) error {
	if rawType, ok := value["type"]; ok && !isJSONNull(rawType) {
		var typ string
		if json.Unmarshal(rawType, &typ) == nil {
			switch strings.ToLower(strings.TrimSpace(typ)) {
			case "input_audio", "audio", "audio_url", "audio_input", "audio_output", "video", "video_url", "video_input", "video_output":
				return NewFieldCapabilityUnsupportedError(field+".type", strings.ToLower(strings.TrimSpace(typ)), http.StatusBadRequest)
			}
		}
	}
	for _, key := range []string{"input_audio", "audio", "audio_url", "video", "video_url", "video_file"} {
		if raw, ok := value[key]; ok && !isJSONNull(raw) {
			return NewFieldCapabilityUnsupportedError(field+"."+key, mediaCapabilityFromKey(key), http.StatusBadRequest)
		}
	}
	return nil
}

func mediaCapabilityFromKey(key string) string {
	lower := strings.ToLower(strings.TrimSpace(key))
	if strings.Contains(lower, "audio") {
		return "audio"
	}
	if strings.Contains(lower, "video") {
		return "video"
	}
	return "media"
}
