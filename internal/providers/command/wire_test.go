package command

import (
	"strings"
	"testing"
)

func TestContentDeltaNDJSONGate(t *testing.T) {
	cases := []struct {
		line string
		want bool
	}{
		{`{"type":"text-delta","id":"t0","text":"Hel"}`, true},
		{`{"type":"reasoning-delta","id":"r0","text":"think"}`, true},
		{`{"type": "text-delta", "id": "t0", "text": "x"}`, true},
		{`{"type":"tool-input-delta","id":"c1","delta":"{"}`, false},
		{`{"type":"finish","finishReason":"stop","totalUsage":{"inputTokens":1}}`, false},
		{`{"type":"error","message":"boom"}`, false},
		{`{"type":"text-delta","id":"t0","text":"x","finishReason":"stop"}`, false},
		{`{"type":"start"}`, false},
	}
	for _, tc := range cases {
		if got := contentDeltaNDJSON(tc.line); got != tc.want {
			t.Fatalf("contentDeltaNDJSON(%s)=%v want %v", tc.line, got, tc.want)
		}
	}
}

func TestStreamEventsObservedUsesContentGate(t *testing.T) {
	body := strings.Join([]string{
		`{"type":"text-delta","id":"t0","text":"Hel"}`,
		`{"type":"text-delta","id":"t0","text":"lo"}`,
		`{"type":"finish","finishReason":"stop","totalUsage":{"inputTokens":1,"outputTokens":1}}`,
	}, "\n")
	var got []generateEvent
	stats := &streamStats{}
	if err := streamEventsObserved(strings.NewReader(body), stats, func(ev generateEvent) error {
		got = append(got, ev)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("events=%d", len(got))
	}
	if got[0].Type != "text-delta" || got[0].Text != "Hel" || got[0].ID != "t0" {
		t.Fatalf("first = %+v", got[0])
	}
	if got[1].Text != "lo" {
		t.Fatalf("second = %+v", got[1])
	}
	if got[2].Type != "finish" || got[2].FinishReason != "stop" || got[2].TotalUsage == nil {
		t.Fatalf("finish = %+v", got[2])
	}
	if !stats.contentSeen || stats.events != 3 {
		t.Fatalf("stats = %+v", *stats)
	}
}
