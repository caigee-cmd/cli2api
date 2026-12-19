package translate

import "encoding/json"

// RewriteJSONModel replaces only the top-level "model" member of a decoded
// JSON object. Native relays hand the caller the upstream body unchanged, so a
// public model alias would otherwise leak the internal upstream model name.
// Decoding into RawMessage keeps every unknown top-level and nested member.
func RewriteJSONModel(raw []byte, model string) ([]byte, error) {
	if model == "" || len(raw) == 0 {
		return raw, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(model)
	if err != nil {
		return nil, err
	}
	// Cheap pass-through: skip remarsal when the public alias already matches.
	if existing, ok := object["model"]; ok && string(existing) == string(encoded) {
		return raw, nil
	}
	object["model"] = encoded
	return json.Marshal(object)
}
