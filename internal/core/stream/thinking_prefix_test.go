package stream

import (
	"strings"
	"testing"
)

func TestEmptyThinkingPrefix(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fragments []string
		want      string
	}{
		{"split tags", []string{"<think", "ing>", " \n", "</thinking", "> answer"}, " answer"},
		{"repeated tags", []string{"<thinking></thinking><thinking> </thinking>", "answer"}, "answer"},
		{"preserve indentation", []string{"\t<thinking> </thinking>\n  code"}, "\t\n  code"},
		{"nonempty tags", []string{"<thinking>", " example</thinking>", " answer"}, "<thinking> example</thinking> answer"},
		{"partial literal", []string{"<thinking>", " </think"}, "<thinking> </think"},
		{"inline example", []string{"Use ", "<thinking> </thinking>", " here"}, "Use <thinking> </thinking> here"},
		{"long whitespace", []string{"<thinking>" + strings.Repeat(" ", 2048), "</thinking>"}, "<thinking>" + strings.Repeat(" ", 2048) + "</thinking>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var prefix EmptyThinkingPrefix
			var output strings.Builder
			for _, fragment := range tc.fragments {
				output.WriteString(prefix.WriteText(fragment))
			}
			output.WriteString(prefix.Finish())
			if got := output.String(); got != tc.want {
				t.Fatalf("output = %q, want %q", got, tc.want)
			}
		})
	}
}
