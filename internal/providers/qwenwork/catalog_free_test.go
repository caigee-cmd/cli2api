package qwenwork

import "testing"

func TestModelInfoMarksZeroCreditModelsFree(t *testing.T) {
	for _, credits := range []string{"0", "x0.0", "x0.0 credits"} {
		info := (modelListEntry{Key: "free", Credits: credits}).modelInfo()
		if !info.Free {
			t.Fatalf("credits %q was not marked free", credits)
		}
	}
	for _, credits := range []string{"", "x0.5", "x2.0 credits"} {
		info := (modelListEntry{Key: "paid", Credits: credits}).modelInfo()
		if info.Free {
			t.Fatalf("credits %q was incorrectly marked free", credits)
		}
	}
}
