package kiro

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const overageLogValueMax = 64

// overageShapeLine describes a getUsageLimits payload for the operator log
// without leaking account data. It names the top-level keys and prints only
// scalar values under keys that mention "overage" or "charge" (switch state,
// capability, cap, rate, billed amount). Email, user id, profile ARN and every
// other value stay out of the line.
func overageShapeLine(base string, body []byte) string {
	var root map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return fmt.Sprintf("host=%s decode_error=%v", base, err)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "host=%s top_keys=%v", base, sortedKeys(root))
	if cfg, ok := root["overageConfiguration"].(map[string]any); ok {
		fmt.Fprintf(&out, " overageConfiguration={%s}", overageScalars(cfg, true))
	} else {
		out.WriteString(" overageConfiguration=absent")
	}
	if info, ok := root["subscriptionInfo"].(map[string]any); ok {
		fmt.Fprintf(&out, " subscriptionInfo={%s}", overageScalars(info, false))
	} else {
		out.WriteString(" subscriptionInfo=absent")
	}
	list, _ := root["usageBreakdownList"].([]any)
	fmt.Fprintf(&out, " breakdowns=%d", len(list))
	for i, raw := range list {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		resource, _ := scalarLogValue(item["resourceType"])
		fmt.Fprintf(&out, " [%d %s keys=%v {%s}]", i, resource, sortedKeys(item), overageScalars(item, false))
	}
	return out.String()
}

// overageScalars prints key=value for scalar entries whose key mentions
// overage or charge. all prints every scalar, for the small overage config.
func overageScalars(m map[string]any, all bool) string {
	parts := make([]string, 0, len(m))
	for _, key := range sortedKeys(m) {
		lower := strings.ToLower(key)
		if !all && !strings.Contains(lower, "overage") && !strings.Contains(lower, "charge") {
			continue
		}
		if value, ok := scalarLogValue(m[key]); ok {
			parts = append(parts, key+"="+value)
		}
	}
	return strings.Join(parts, " ")
}

func scalarLogValue(v any) (string, bool) {
	switch x := v.(type) {
	case json.Number:
		return x.String(), true
	case bool:
		return fmt.Sprintf("%t", x), true
	case string:
		if len(x) > overageLogValueMax {
			x = x[:overageLogValueMax]
		}
		return x, true
	case nil:
		return "null", true
	default:
		return "", false
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
