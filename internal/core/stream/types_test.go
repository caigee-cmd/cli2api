package stream

import "testing"

func intPtr(v int) *int { return &v }

func TestMergeUsageKeepsEarlierCacheReading(t *testing.T) {
	stats := RelayStats{
		PromptTokens:    intPtr(120),
		CacheReadTokens: intPtr(40),
		CachedTokens:    intPtr(40),
	}
	// A later frame omits cache fields; the earlier cache-hit reading must not
	// be overwritten with nil.
	stats.MergeUsage(RelayStats{
		PromptTokens:     intPtr(150),
		CompletionTokens: intPtr(10),
	})
	if stats.CacheReadTokens == nil || *stats.CacheReadTokens != 40 {
		t.Fatalf("cache read dropped: %+v", stats.CacheReadTokens)
	}
	if stats.CachedTokens == nil || *stats.CachedTokens != 40 {
		t.Fatalf("cached tokens dropped: %+v", stats.CachedTokens)
	}
	if *stats.PromptTokens != 150 || *stats.CompletionTokens != 10 {
		t.Fatalf("later totals not merged: %+v", stats)
	}
}

func TestMergeUsageDoesNotClobberBookkeeping(t *testing.T) {
	stats := RelayStats{SawDone: true, SSEEventCount: 7, BytesRead: 999, LastEvent: "message_stop"}
	stats.MergeUsage(RelayStats{})
	if !stats.SawDone || stats.SSEEventCount != 7 || stats.BytesRead != 999 || stats.LastEvent != "message_stop" {
		t.Fatalf("bookkeeping clobbered by merge: %+v", stats)
	}
}
