package toolcall

import (
	"encoding/json"
	"strings"
)

const maxCloseClosers = 24

// RepairArguments attempts formatting-level repair only. It returns ok=false
// when a value was cut mid-string, so callers never receive a value the model
// did not finish writing.
func RepairArguments(raw string) (string, bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "{}", true
	}
	if json.Valid([]byte(text)) {
		return text, true
	}
	candidates := argumentRepairCandidates(text)
	for _, candidate := range candidates {
		if json.Valid([]byte(candidate)) {
			return candidate, true
		}
	}
	for _, candidate := range candidates {
		if closed, ok := closeArgumentTail(candidate); ok {
			return closed, true
		}
	}
	if prefix, ok := decodeArgumentPrefix(text); ok {
		return prefix, true
	}
	return "", false
}

func decodeArgumentPrefix(text string) (string, bool) {
	decoder := json.NewDecoder(strings.NewReader(text))
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "", false
	}
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		return "", false
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", false
	}
	return string(encoded), true
}

func argumentRepairCandidates(text string) []string {
	candidates := []string{text}
	if withoutTrailing := stripTrailingCommas(text); withoutTrailing != text {
		candidates = append(candidates, withoutTrailing)
	}
	if escaped := escapeBareQuotes(text); escaped != text {
		candidates = append(candidates, escaped, stripTrailingCommas(escaped))
	}
	return candidates
}

// stripTrailingCommas removes `,` that directly precede a closing brace or
// bracket, which models emit routinely and strict JSON rejects.
func stripTrailingCommas(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	for index := 0; index < len(text); index++ {
		character := text[index]
		if character == ',' {
			next := index + 1
			for next < len(text) && isJSONSpace(text[next]) {
				next++
			}
			if next < len(text) && (text[next] == '}' || text[next] == ']') {
				continue
			}
		}
		out.WriteByte(character)
	}
	return out.String()
}

// escapeBareQuotes escapes `"` characters that appear inside a JSON string
// value. A closing quote is accepted only when the next non-space byte is one
// of `, } ] :` or the end of the buffer.
func escapeBareQuotes(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	inString := false
	for index := 0; index < len(text); {
		character := text[index]
		if !inString {
			out.WriteByte(character)
			if character == '"' {
				inString = true
			}
			index++
			continue
		}
		if character == '\\' && index+1 < len(text) {
			out.WriteString(text[index : index+2])
			index += 2
			continue
		}
		if character == '"' {
			next := index + 1
			for next < len(text) && isJSONSpace(text[next]) {
				next++
			}
			if next >= len(text) || strings.IndexByte(",}]:", text[next]) >= 0 {
				out.WriteByte(character)
				inString = false
			} else {
				out.WriteString(`\"`)
			}
			index++
			continue
		}
		out.WriteByte(character)
		index++
	}
	return out.String()
}

// closeArgumentTail appends the closers the model never got to emit, but only
// when no string is left open - a value cut mid-string stays unrepaired.
func closeArgumentTail(text string) (string, bool) {
	stack := make([]byte, 0, maxCloseClosers)
	var out strings.Builder
	out.Grow(len(text) + maxCloseClosers)
	inString := false
	for index := 0; index < len(text); index++ {
		character := text[index]
		if inString {
			out.WriteByte(character)
			if character == '\\' && index+1 < len(text) {
				out.WriteByte(text[index+1])
				index++
				continue
			}
			if character == '"' {
				inString = false
			}
			continue
		}
		switch character {
		case '"':
			inString = true
			out.WriteByte(character)
		case '{', '[':
			if len(stack) >= maxCloseClosers {
				return "", false
			}
			stack = append(stack, character)
			out.WriteByte(character)
		case '}', ']':
			if len(stack) == 0 {
				return "", false
			}
			open := stack[len(stack)-1]
			if (character == '}' && open != '{') || (character == ']' && open != '[') {
				return "", false
			}
			stack = stack[:len(stack)-1]
			out.WriteByte(character)
		default:
			out.WriteByte(character)
		}
	}
	if inString || len(stack) == 0 {
		return "", false
	}
	for index := len(stack) - 1; index >= 0; index-- {
		if stack[index] == '{' {
			out.WriteString("}")
		} else {
			out.WriteString("]")
		}
	}
	closed := stripTrailingCommas(out.String())
	if json.Valid([]byte(closed)) {
		return closed, true
	}
	return "", false
}

func isJSONSpace(character byte) bool {
	return character == ' ' || character == '\t' || character == '\n' || character == '\r'
}
