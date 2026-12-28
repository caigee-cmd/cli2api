package executor

import "testing"

func TestStreamRouteHintSetFrozenAfterHeadersCommitted(t *testing.T) {
	hint := &StreamRouteHint{}
	hint.Set("a", "qoder")
	hint.MarkHeadersCommitted()
	hint.Set("b", "workbuddy")
	accountID, provider := hint.Get()
	if accountID != "a" || provider != "qoder" {
		t.Fatalf("hint = %s/%s after commit; want frozen a/qoder", accountID, provider)
	}
	if !hint.HeadersCommitted() {
		t.Fatal("expected HeadersCommitted")
	}
}
