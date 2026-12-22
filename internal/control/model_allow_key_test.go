package control

import "testing"

func TestModelAllowKeyStripsOnlyRouteProviderPrefixes(t *testing.T) {
	cases := map[string]string{
		"qoder/glm-5.2":                      "glm-5.2",
		"workbuddy-cn/glm-5.3":               "glm-5.3",
		"muse/global-model":                  "global-model",
		"DeepSeek: DeepSeek V4.1 Flash":      "deepseek-v4.1-flash",
		"command/deepseek/deepseek-v4-pro":   "deepseek/deepseek-v4-pro",
		"command/moonshotai/deepseek-v4-pro": "moonshotai/deepseek-v4-pro",
	}
	for input, want := range cases {
		if got := modelAllowKey(input); got != want {
			t.Errorf("modelAllowKey(%q) = %q, want %q", input, got, want)
		}
	}
}
