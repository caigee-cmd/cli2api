package toolcall

import (
	"encoding/json"
	"fmt"
	"strings"
)

const defaultParameters = `{"type":"object","properties":{}}`

// ParseRequest parses the normalized OpenAI tool array and selector used by
// all current adapters. It also accepts flat Responses function declarations so
// a native Responses body can be validated before an adapter is chosen.
func ParseRequest(protocol Protocol, tools, choice json.RawMessage, parallel *bool, repair RepairMode) (Request, error) {
	if protocol == "" {
		protocol = ProtocolChat
	}
	if repair == "" {
		repair = RepairSafe
	}
	request := Request{Protocol: protocol, Policy: Policy{Repair: repair, Schema: SchemaRelaxed}}
	specs, diagnostics, err := parseSpecs(protocol, tools)
	if err != nil {
		return Request{}, err
	}
	request.Specs = specs
	request.Diagnostics = diagnostics
	for _, spec := range specs {
		if spec.Strict {
			request.Policy.Schema = SchemaStrict
			break
		}
	}
	request.Policy.Parallel = cloneBool(parallel)
	parsedChoice, diagnostic, err := parseChoice(specs, choice)
	if err != nil {
		return Request{}, err
	}
	if diagnostic != "" {
		request.Diagnostics = append(request.Diagnostics, diagnostic)
	}
	request.Choice = parsedChoice
	return request, nil
}

func cloneBool(value *bool) *bool {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func parseSpecs(protocol Protocol, raw json.RawMessage) ([]Spec, []string, error) {
	if emptyJSON(raw) {
		return nil, nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, nil, fmt.Errorf("tools must be an array")
	}
	specs := make([]Spec, 0, len(items))
	diagnostics := make([]string, 0)
	seen := map[string]int{}
	appendSpec := func(spec Spec) error {
		if strings.TrimSpace(spec.Name) == "" {
			return fmt.Errorf("tool name required")
		}
		if index, exists := seen[spec.Name]; exists {
			return fmt.Errorf("duplicate tool name %q (tools[%d])", spec.Name, index)
		}
		seen[spec.Name] = len(specs)
		specs = append(specs, spec)
		return nil
	}
	for index, item := range items {
		var object map[string]json.RawMessage
		if err := json.Unmarshal(item, &object); err != nil {
			return nil, nil, fmt.Errorf("tools[%d] must be an object", index)
		}
		kind := strings.ToLower(strings.TrimSpace(rawString(object["type"])))
		switch kind {
		case "namespace":
			namespace := strings.TrimSpace(rawString(object["name"]))
			nested, nestedDiagnostics, err := parseNamespace(protocol, namespace, object["tools"])
			if err != nil {
				return nil, nil, fmt.Errorf("tools[%d]: %w", index, err)
			}
			diagnostics = append(diagnostics, nestedDiagnostics...)
			for _, spec := range nested {
				if err := appendSpec(spec); err != nil {
					return nil, nil, fmt.Errorf("tools[%d]: %w", index, err)
				}
			}
		case "mcp", "web_search", "web_search_preview":
			diagnostics = append(diagnostics, fmt.Sprintf("hosted tool tools[%d] type %q is not executable", index, kind))
		case "custom":
			name := strings.TrimSpace(rawString(object["name"]))
			if name == "" {
				return nil, nil, fmt.Errorf("tools[%d].name required", index)
			}
			parameters := customParameters()
			spec := Spec{
				Name:         customWireName("", name),
				OriginalName: name,
				Description:  rawString(object["description"]),
				Parameters:   parameters,
				Custom:       true,
				Source:       protocol,
			}
			if format := strings.TrimSpace(string(object["format"])); format != "" && format != "null" {
				spec.Description = strings.TrimSpace(spec.Description + "\n\nCustom tool input format:\n" + format)
			}
			if err := appendSpec(spec); err != nil {
				return nil, nil, fmt.Errorf("tools[%d]: %w", index, err)
			}
		case "function", "":
			spec, err := parseFunctionSpec(protocol, object)
			if err != nil {
				return nil, nil, fmt.Errorf("tools[%d]: %w", index, err)
			}
			if err := appendSpec(spec); err != nil {
				return nil, nil, fmt.Errorf("tools[%d]: %w", index, err)
			}
		default:
			diagnostics = append(diagnostics, fmt.Sprintf("tool tools[%d] type %q is not supported", index, kind))
		}
	}
	return specs, diagnostics, nil
}

func parseNamespace(protocol Protocol, namespace string, raw json.RawMessage) ([]Spec, []string, error) {
	if emptyJSON(raw) {
		return nil, nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, nil, fmt.Errorf("namespace tools must be an array")
	}
	specs := make([]Spec, 0, len(items))
	diagnostics := make([]string, 0)
	for index, item := range items {
		var object map[string]json.RawMessage
		if err := json.Unmarshal(item, &object); err != nil {
			return nil, nil, fmt.Errorf("namespace tools[%d] must be an object", index)
		}
		kind := strings.ToLower(strings.TrimSpace(rawString(object["type"])))
		if kind != "" && kind != "function" && kind != "custom" {
			diagnostics = append(diagnostics, fmt.Sprintf("namespace tool %q type %q is not supported", namespace, kind))
			continue
		}
		name := strings.TrimSpace(rawString(object["name"]))
		if name == "" {
			return nil, nil, fmt.Errorf("namespace tools[%d].name required", index)
		}
		spec := Spec{
			Name:         qualifyName(namespace, name),
			OriginalName: name,
			Namespace:    namespace,
			Description:  rawString(object["description"]),
			Parameters:   json.RawMessage(defaultParameters),
			Source:       protocol,
		}
		if kind == "custom" {
			spec.Name = qualifyName(namespace, customWireName("", name))
			spec.Custom = true
			spec.Parameters = customParameters()
		} else {
			parameters := rawJSON(object["parameters"])
			if len(parameters) == 0 {
				parameters = rawJSON(object["input_schema"])
			}
			if len(parameters) > 0 {
				spec.Parameters = parameters
			}
			var strict bool
			if json.Unmarshal(object["strict"], &strict) == nil {
				spec.Strict = strict
			}
		}
		if err := validateSpecSchema(spec); err != nil {
			return nil, nil, fmt.Errorf("namespace tool %q: %w", spec.Name, err)
		}
		specs = append(specs, spec)
	}
	return specs, diagnostics, nil
}

func parseFunctionSpec(protocol Protocol, object map[string]json.RawMessage) (Spec, error) {
	var function map[string]json.RawMessage
	if raw := rawJSON(object["function"]); len(raw) > 0 {
		_ = json.Unmarshal(raw, &function)
	}
	name := firstNonEmpty(rawString(function["name"]), rawString(object["name"]))
	description := firstNonEmpty(rawString(function["description"]), rawString(object["description"]))
	parameters := firstNonEmptyRaw(rawJSON(function["parameters"]), rawJSON(object["parameters"]), rawJSON(object["input_schema"]))
	if len(parameters) == 0 {
		parameters = json.RawMessage(defaultParameters)
	}
	var strict bool
	if json.Unmarshal(function["strict"], &strict) != nil {
		_ = json.Unmarshal(object["strict"], &strict)
	}
	spec := Spec{
		Name:         strings.TrimSpace(name),
		OriginalName: strings.TrimSpace(name),
		Description:  description,
		Parameters:   parameters,
		Strict:       strict,
		Source:       protocol,
	}
	if namespace := strings.TrimSpace(rawString(object["namespace"])); namespace != "" {
		spec.Namespace = namespace
		spec.Name = qualifyName(namespace, spec.Name)
	}
	if err := validateSpecSchema(spec); err != nil {
		return Spec{}, err
	}
	return spec, nil
}

func validateSpecSchema(spec Spec) error {
	if strings.TrimSpace(spec.Name) == "" {
		return fmt.Errorf("tool name required")
	}
	if len(spec.Parameters) == 0 || string(spec.Parameters) == "null" {
		spec.Parameters = json.RawMessage(defaultParameters)
	}
	return ValidateSchema(spec.Parameters)
}

func parseChoice(specs []Spec, raw json.RawMessage) (Choice, string, error) {
	if emptyJSON(raw) {
		return Choice{Mode: ChoiceUnspecified}, "", nil
	}
	text, isString := rawStringOK(raw)
	if isString {
		switch strings.ToLower(strings.TrimSpace(text)) {
		case "none":
			return Choice{Mode: ChoiceNone}, "", nil
		case "auto":
			if len(specs) == 0 {
				return Choice{Mode: ChoiceUnspecified}, "tool_choice auto dropped: no executable tools were declared", nil
			}
			return Choice{Mode: ChoiceAuto}, "", nil
		case "required", "any":
			if len(specs) == 0 {
				return Choice{}, "", fmt.Errorf("tool_choice requires executable tools")
			}
			return Choice{Mode: ChoiceRequired}, "", nil
		default:
			name := strings.TrimSpace(text)
			if name == "" {
				return Choice{}, "", fmt.Errorf("tool_choice name required")
			}
			if _, ok := findSpec(specs, name); !ok {
				return Choice{}, "", fmt.Errorf("tool_choice references undeclared tool %q", name)
			}
			return Choice{Mode: ChoiceNamed, Name: name}, "", nil
		}
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return Choice{}, "", fmt.Errorf("tool_choice must be a string or an object")
	}
	kind := strings.ToLower(strings.TrimSpace(rawString(object["type"])))
	switch kind {
	case "none":
		return Choice{Mode: ChoiceNone}, "", nil
	case "auto":
		if len(specs) == 0 {
			return Choice{Mode: ChoiceUnspecified}, "tool_choice auto dropped: no executable tools were declared", nil
		}
		return Choice{Mode: ChoiceAuto}, "", nil
	case "required", "any":
		if len(specs) == 0 {
			return Choice{}, "", fmt.Errorf("tool_choice requires executable tools")
		}
		return Choice{Mode: ChoiceRequired}, "", nil
	case "function", "custom", "tool":
		name := strings.TrimSpace(rawString(object["name"]))
		if name == "" {
			var function map[string]json.RawMessage
			if json.Unmarshal(rawJSON(object["function"]), &function) == nil {
				name = strings.TrimSpace(rawString(function["name"]))
			}
		}
		if kind == "custom" {
			name = customWireName(rawString(object["namespace"]), name)
		}
		if namespace := strings.TrimSpace(rawString(object["namespace"])); namespace != "" {
			name = qualifyName(namespace, name)
		}
		if name == "" {
			return Choice{}, "", fmt.Errorf("tool_choice.name required")
		}
		if _, ok := findSpec(specs, name); !ok {
			return Choice{}, "", fmt.Errorf("tool_choice references undeclared tool %q", name)
		}
		return Choice{Mode: ChoiceNamed, Name: name}, "", nil
	default:
		return Choice{}, "", fmt.Errorf("tool_choice type %q is not supported", kind)
	}
}

func findSpec(specs []Spec, name string) (Spec, bool) {
	for _, spec := range specs {
		if spec.Name == name {
			return spec, true
		}
	}
	return Spec{}, false
}

func customWireName(namespace, name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		return "__codex_custom__" + name
	}
	return strings.TrimRight(namespace, "_") + "__codex_custom__" + name
}

func qualifyName(namespace, name string) string {
	name = strings.TrimSpace(name)
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		return name
	}
	return namespace + "__" + name
}

func customParameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"input":{"type":"string","description":"Raw freeform input for the custom tool."}},"required":["input"],"additionalProperties":false}`)
}

func emptyJSON(raw json.RawMessage) bool {
	text := strings.TrimSpace(string(raw))
	return text == "" || text == "null" || text == "[]"
}

func rawJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return raw
}

func firstNonEmptyRaw(values ...json.RawMessage) json.RawMessage {
	for _, value := range values {
		if len(value) > 0 && string(value) != "null" {
			return value
		}
	}
	return nil
}

func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) == nil {
		return value
	}
	return ""
}

func rawStringOK(raw json.RawMessage) (string, bool) {
	var value string
	if json.Unmarshal(raw, &value) == nil {
		return value, true
	}
	return "", false
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
