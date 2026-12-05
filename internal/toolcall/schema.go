package toolcall

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// ValidateSchema performs the structural checks a routing/adapter contract
// needs before a tool is advertised. It intentionally accepts unknown JSON
// Schema keywords, but rejects malformed type/properties/required shapes.
func ValidateSchema(raw json.RawMessage) error {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return nil
	}
	if text == "true" || text == "false" {
		return nil
	}
	var schema map[string]json.RawMessage
	if err := json.Unmarshal(raw, &schema); err != nil {
		return fmt.Errorf("tool schema must be an object")
	}
	return validateSchemaNode(schema, 0)
}

func validateSchemaNode(schema map[string]json.RawMessage, depth int) error {
	if depth > 64 {
		return fmt.Errorf("tool schema nesting exceeds 64 levels")
	}
	if refRaw, ok := schema["$ref"]; ok {
		var ref string
		if err := json.Unmarshal(refRaw, &ref); err != nil {
			return fmt.Errorf("schema $ref must be a string")
		}
		ref = strings.TrimSpace(ref)
		if ref == "" || ref[0] != '#' {
			return fmt.Errorf("schema $ref %q is not a local JSON pointer", ref)
		}
	}
	if typeRaw, ok := schema["type"]; ok {
		if err := validateSchemaType(typeRaw); err != nil {
			return err
		}
	}
	if propertiesRaw, ok := schema["properties"]; ok {
		var properties map[string]json.RawMessage
		if err := json.Unmarshal(propertiesRaw, &properties); err != nil {
			return fmt.Errorf("schema properties must be an object")
		}
		for name, property := range properties {
			var child map[string]json.RawMessage
			if err := json.Unmarshal(property, &child); err != nil {
				return fmt.Errorf("schema property %q must be an object", name)
			}
			if err := validateSchemaNode(child, depth+1); err != nil {
				return fmt.Errorf("schema property %q: %w", name, err)
			}
		}
	}
	if requiredRaw, ok := schema["required"]; ok {
		var required []string
		if err := json.Unmarshal(requiredRaw, &required); err != nil {
			return fmt.Errorf("schema required must be an array of strings")
		}
		propertiesRaw := schema["properties"]
		var properties map[string]json.RawMessage
		if len(propertiesRaw) > 0 {
			_ = json.Unmarshal(propertiesRaw, &properties)
		}
		for _, name := range required {
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("schema required contains an empty name")
			}
			if _, exists := properties[name]; !exists {
				return fmt.Errorf("schema required names undeclared property %q", name)
			}
		}
	}
	if itemsRaw, ok := schema["items"]; ok {
		var child map[string]json.RawMessage
		if err := json.Unmarshal(itemsRaw, &child); err != nil {
			return fmt.Errorf("schema items must be an object")
		}
		if err := validateSchemaNode(child, depth+1); err != nil {
			return fmt.Errorf("schema items: %w", err)
		}
	}
	if additionalRaw, ok := schema["additionalProperties"]; ok {
		text := strings.TrimSpace(string(additionalRaw))
		if text != "true" && text != "false" {
			var child map[string]json.RawMessage
			if err := json.Unmarshal(additionalRaw, &child); err != nil {
				return fmt.Errorf("schema additionalProperties must be bool or object")
			}
			if err := validateSchemaNode(child, depth+1); err != nil {
				return fmt.Errorf("schema additionalProperties: %w", err)
			}
		}
	}
	for _, keyword := range []string{"anyOf", "oneOf", "allOf"} {
		raw, ok := schema[keyword]
		if !ok {
			continue
		}
		var children []json.RawMessage
		if err := json.Unmarshal(raw, &children); err != nil || len(children) == 0 {
			return fmt.Errorf("schema %s must be a non-empty array", keyword)
		}
		for index, childRaw := range children {
			var child map[string]json.RawMessage
			if err := json.Unmarshal(childRaw, &child); err != nil {
				return fmt.Errorf("schema %s[%d] must be an object", keyword, index)
			}
			if err := validateSchemaNode(child, depth+1); err != nil {
				return fmt.Errorf("schema %s[%d]: %w", keyword, index, err)
			}
		}
	}
	for _, keyword := range []string{"$defs", "definitions"} {
		raw, ok := schema[keyword]
		if !ok {
			continue
		}
		var definitions map[string]json.RawMessage
		if err := json.Unmarshal(raw, &definitions); err != nil {
			return fmt.Errorf("schema %s must be an object", keyword)
		}
		for name, childRaw := range definitions {
			var child map[string]json.RawMessage
			if err := json.Unmarshal(childRaw, &child); err != nil {
				return fmt.Errorf("schema %s.%s must be an object", keyword, name)
			}
			if err := validateSchemaNode(child, depth+1); err != nil {
				return fmt.Errorf("schema %s.%s: %w", keyword, name, err)
			}
		}
	}
	return nil
}

func validateSchemaType(raw json.RawMessage) error {
	var single string
	if json.Unmarshal(raw, &single) == nil {
		return validateTypeName(single)
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		if len(list) == 0 {
			return fmt.Errorf("schema type array must not be empty")
		}
		for _, item := range list {
			if err := validateTypeName(item); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("schema type must be a string or string array")
}

func validateTypeName(name string) error {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "object", "array", "string", "number", "integer", "boolean", "null":
		return nil
	default:
		return fmt.Errorf("schema type %q is not supported", name)
	}
}

// ValidateArguments validates one call's argument bytes against its spec. It
// repairs only when the request policy explicitly allows safe repair. This is
// the strict combined check; the relaxed turn reducer uses decodeArguments and
// MatchSpecSchema separately so a schema mismatch becomes a diagnostic.
func ValidateArguments(spec Spec, raw string, mode RepairMode) (json.RawMessage, bool, error) {
	normalized, value, repaired, err := decodeArguments(raw, mode)
	if err != nil {
		return nil, false, fmt.Errorf("tool %q %w", spec.Name, err)
	}
	if err := MatchSpecSchema(spec, value); err != nil {
		return nil, false, fmt.Errorf("tool %q arguments do not match schema: %w", spec.Name, err)
	}
	return normalized, repaired, nil
}

// decodeArguments repairs and normalizes raw argument bytes without enforcing
// the declared schema. It returns the encoded value, the decoded value, and
// whether safe repair was applied.
func decodeArguments(raw string, mode RepairMode) (json.RawMessage, any, bool, error) {
	text := strings.TrimSpace(raw)
	repaired := false
	if text == "" {
		text = "{}"
		repaired = true
	}
	if !json.Valid([]byte(text)) {
		switch mode {
		case RepairSafe:
			fixed, ok := RepairArguments(text)
			if !ok {
				return nil, nil, false, fmt.Errorf("arguments are not valid JSON")
			}
			text, repaired = fixed, true
		default:
			return nil, nil, false, fmt.Errorf("arguments are not valid JSON")
		}
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader([]byte(text)))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, nil, false, fmt.Errorf("arguments are not valid JSON: %w", err)
	}
	normalized, err := json.Marshal(value)
	if err != nil {
		return nil, nil, false, fmt.Errorf("arguments cannot be encoded: %w", err)
	}
	return normalized, value, repaired, nil
}

// MatchSpecSchema validates the decoded value against the spec schema. A spec
// without parameters imposes no schema constraint.
func MatchSpecSchema(spec Spec, value any) error {
	if len(spec.Parameters) == 0 || string(spec.Parameters) == "null" {
		return nil
	}
	var schema any
	if err := json.Unmarshal(spec.Parameters, &schema); err != nil {
		return fmt.Errorf("tool %q schema is invalid: %w", spec.Name, err)
	}
	return validateValue(schema, schema, value, 0)
}

func validateValue(root, schema, value any, depth int) error {
	if depth > 64 {
		return fmt.Errorf("schema nesting exceeds 64 levels")
	}
	switch typed := schema.(type) {
	case bool:
		if !typed {
			return fmt.Errorf("schema is false")
		}
		return nil
	case map[string]any:
		if ref, ok := typed["$ref"].(string); ok && strings.TrimSpace(ref) != "" {
			resolved, err := resolveSchemaRef(root, ref)
			if err != nil {
				return err
			}
			if err := validateValue(root, resolved, value, depth+1); err != nil {
				return fmt.Errorf("$ref %q: %w", ref, err)
			}
		}
		if enum, ok := typed["enum"].([]any); ok && len(enum) > 0 {
			matched := false
			for _, candidate := range enum {
				if jsonEqual(candidate, value) {
					matched = true
					break
				}
			}
			if !matched {
				return fmt.Errorf("value is not in enum")
			}
		}
		if constant, ok := typed["const"]; ok && !jsonEqual(constant, value) {
			return fmt.Errorf("value does not equal const")
		}
		if err := validateComposed(root, typed, value, depth); err != nil {
			return err
		}
		if typeValue, ok := typed["type"]; ok {
			if err := matchType(typeValue, value); err != nil {
				return err
			}
		}
		switch value.(type) {
		case map[string]any:
			return validateObject(root, typed, value.(map[string]any), depth)
		case []any:
			return validateArray(root, typed, value.([]any), depth)
		}
		return nil
	default:
		return fmt.Errorf("schema must be an object or bool")
	}
}

func resolveSchemaRef(root any, ref string) (any, error) {
	ref = strings.TrimSpace(ref)
	if ref == "#" {
		return root, nil
	}
	if !strings.HasPrefix(ref, "#/") {
		return nil, fmt.Errorf("$ref %q is not a local JSON pointer", ref)
	}
	current := root
	for _, token := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		token = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
		switch node := current.(type) {
		case map[string]any:
			value, ok := node[token]
			if !ok {
				return nil, fmt.Errorf("$ref %q does not resolve", ref)
			}
			current = value
		case []any:
			index, err := strconv.Atoi(token)
			if err != nil || index < 0 || index >= len(node) {
				return nil, fmt.Errorf("$ref %q does not resolve", ref)
			}
			current = node[index]
		default:
			return nil, fmt.Errorf("$ref %q does not resolve", ref)
		}
	}
	return current, nil
}

func validateComposed(root any, schema map[string]any, value any, depth int) error {
	if anyOf, ok := schema["anyOf"].([]any); ok && len(anyOf) > 0 {
		matched := false
		for _, candidate := range anyOf {
			if validateValue(root, candidate, value, depth+1) == nil {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("value matches no anyOf branch")
		}
	}
	if oneOf, ok := schema["oneOf"].([]any); ok && len(oneOf) > 0 {
		matches := 0
		for _, candidate := range oneOf {
			if validateValue(root, candidate, value, depth+1) == nil {
				matches++
			}
		}
		if matches != 1 {
			return fmt.Errorf("value matches %d oneOf branches", matches)
		}
	}
	if allOf, ok := schema["allOf"].([]any); ok {
		for _, candidate := range allOf {
			if err := validateValue(root, candidate, value, depth+1); err != nil {
				return fmt.Errorf("allOf: %w", err)
			}
		}
	}
	return nil
}

func validateObject(root any, schema map[string]any, object map[string]any, depth int) error {
	properties, _ := schema["properties"].(map[string]any)
	if required, ok := schema["required"].([]any); ok {
		for _, nameValue := range required {
			name, _ := nameValue.(string)
			if _, exists := object[name]; !exists {
				return fmt.Errorf("required property %q is missing", name)
			}
		}
	}
	for name, value := range object {
		property, declared := properties[name]
		if declared {
			if err := validateValue(root, property, value, depth+1); err != nil {
				return fmt.Errorf("property %q: %w", name, err)
			}
			continue
		}
		if additional, ok := schema["additionalProperties"]; ok {
			switch additional := additional.(type) {
			case bool:
				if !additional {
					return fmt.Errorf("additional property %q is not allowed", name)
				}
			case map[string]any:
				if err := validateValue(root, additional, value, depth+1); err != nil {
					return fmt.Errorf("additional property %q: %w", name, err)
				}
			}
		}
	}
	return nil
}

func validateArray(root any, schema map[string]any, array []any, depth int) error {
	items, ok := schema["items"]
	if !ok {
		return nil
	}
	for index, value := range array {
		if err := validateValue(root, items, value, depth+1); err != nil {
			return fmt.Errorf("item %d: %w", index, err)
		}
	}
	return nil
}

func matchType(typeValue any, value any) error {
	switch typed := typeValue.(type) {
	case string:
		if typeMatches(typed, value) {
			return nil
		}
		return fmt.Errorf("value is %s, want %s", valueType(value), typed)
	case []any:
		for _, candidate := range typed {
			name, _ := candidate.(string)
			if typeMatches(name, value) {
				return nil
			}
		}
		return fmt.Errorf("value is %s, want one of %v", valueType(value), typed)
	default:
		return fmt.Errorf("schema type is invalid")
	}
}

func typeMatches(name string, value any) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "null":
		return value == nil
	case "number":
		switch value.(type) {
		case json.Number, float64, int, int64:
			return true
		}
		return false
	case "integer":
		number, ok := value.(json.Number)
		if !ok {
			return false
		}
		text := number.String()
		return !strings.ContainsAny(text, ".eE")
	default:
		return false
	}
}

func valueType(value any) string {
	switch value.(type) {
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case bool:
		return "boolean"
	case nil:
		return "null"
	case json.Number, float64, int, int64:
		return "number"
	default:
		return fmt.Sprintf("%T", value)
	}
}

func jsonEqual(left, right any) bool {
	leftJSON, leftErr := json.Marshal(left)
	rightJSON, rightErr := json.Marshal(right)
	if leftErr != nil || rightErr != nil {
		return false
	}
	return bytes.Equal(leftJSON, rightJSON)
}

// Numeric helpers are kept here so future schema keywords can use the same
// exact representation as the validated value.
func numberString(value any) string {
	switch typed := value.(type) {
	case json.Number:
		return typed.String()
	case float64:
		return strconv.FormatFloat(typed, 'g', -1, 64)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	default:
		return ""
	}
}
