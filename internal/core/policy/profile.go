package policy

import "fmt"

// Profile is a named transform set (none / compat / strict).
type Profile string

const (
	ProfileNone   Profile = "none"
	ProfileCompat Profile = "compat"
	ProfileStrict Profile = "strict"
)

var profiles = map[Profile][]string{
	ProfileNone:   nil,
	ProfileCompat: {"workbuddy.cache_retention"},
	ProfileStrict: {
		"workbuddy.force_stream",
		"workbuddy.normalize_tool_choice",
		"workbuddy.normalize_tools",
		"workbuddy.drop_empty_tools",
		"workbuddy.merge_adjacent_tool_calls",
		"workbuddy.repair_tool_sequence",
		"workbuddy.normalize_empty_content",
		"workbuddy.normalize_developer_roles",
		"workbuddy.ensure_leading_system",
		"workbuddy.sanitize_openai_wire",
		"workbuddy.sanitize_waf",
	},
}

// TransformsForProfile returns registered transform names for a profile.
func TransformsForProfile(p Profile) ([]string, error) {
	ids, ok := profiles[p]
	if !ok {
		return nil, fmt.Errorf("unknown profile %q", p)
	}
	return append([]string(nil), ids...), nil
}
