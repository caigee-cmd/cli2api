// Package policy is the v2 transform registry (Class Protocol/Compat, Trace).
// Operator/invent transforms are rejected at registration time.
package policy

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// Class labels why a transform exists.
type Class string

const (
	ClassProtocol Class = "protocol" // omit → upstream 4xx/empty
	ClassCompat   Class = "compat"   // opt-in account/env
	ClassOperator Class = "operator" // invent — forbidden
)

// Transform mutates an outbound JSON object. Must be pure aside from reading env.
type Transform func(body map[string]any) TraceEntry

// TraceEntry records one applied transform for outbound audit (C8).
type TraceEntry struct {
	Name   string `json:"name"`
	Class  Class  `json:"class"`
	Detail string `json:"detail,omitempty"`
}

type registered struct {
	name  string
	class Class
	fn    Transform
}

var (
	mu       sync.RWMutex
	registry = map[string]registered{}
)

// Register adds a named transform. ClassOperator is rejected.
func Register(name string, class Class, fn Transform) error {
	name = strings.TrimSpace(name)
	if name == "" || fn == nil {
		return fmt.Errorf("transform name and fn required")
	}
	if class == ClassOperator {
		return fmt.Errorf("operator/invent transforms are forbidden")
	}
	if class != ClassProtocol && class != ClassCompat {
		return fmt.Errorf("unknown transform class %q", class)
	}
	mu.Lock()
	defer mu.Unlock()
	registry[name] = registered{name: name, class: class, fn: fn}
	return nil
}

// MustRegister panics on Register error (init hooks).
func MustRegister(name string, class Class, fn Transform) {
	if err := Register(name, class, fn); err != nil {
		panic(err)
	}
}

// Apply runs named transforms in order and returns the body plus Trace.
func Apply(body map[string]any, names []string) (map[string]any, []TraceEntry, error) {
	if body == nil {
		body = map[string]any{}
	}
	var trace []TraceEntry
	if len(names) > 0 {
		trace = make([]TraceEntry, 0, len(names))
	}
	mu.RLock()
	defer mu.RUnlock()
	for _, name := range names {
		reg, ok := registry[name]
		if !ok {
			return body, trace, fmt.Errorf("unknown transform %q", name)
		}
		entry := reg.fn(body)
		if entry.Name == "" {
			entry.Name = reg.name
		}
		if entry.Class == "" {
			entry.Class = reg.class
		}
		if entry.Class == ClassOperator {
			return body, trace, fmt.Errorf("operator class emitted by %q", name)
		}
		trace = append(trace, entry)
	}
	return body, trace, nil
}

// ApplyJSON unmarshals, applies, remarshals.
func ApplyJSON(src []byte, names []string) (out []byte, trace []TraceEntry, err error) {
	var body map[string]any
	if len(src) == 0 {
		return src, nil, nil
	}
	if err := json.Unmarshal(src, &body); err != nil {
		return src, nil, nil
	}
	body, trace, err = Apply(body, names)
	if err != nil {
		return nil, trace, err
	}
	out, err = json.Marshal(body)
	return out, trace, err
}

// HasOperator reports whether any TraceEntry is Operator (should always be false).
func HasOperator(trace []TraceEntry) bool {
	for _, e := range trace {
		if e.Class == ClassOperator {
			return true
		}
	}
	return false
}
