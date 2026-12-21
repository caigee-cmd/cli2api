package reqtiming

import (
	"context"
	"testing"
	"time"
)

func TestSampleTracksFirstMilestones(t *testing.T) {
	received := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	sample := New(received)
	ctx := With(context.Background(), sample)
	if FromContext(ctx) != sample {
		t.Fatal("context did not retain the timing sample")
	}
	if sample.ParseMilliseconds() != nil {
		t.Fatal("unset milestones must remain unobserved")
	}

	sample.MarkParsed(received.Add(12 * time.Millisecond))

	if got := sample.ParseMilliseconds(); got == nil || *got != 12 {
		t.Fatalf("parse_ms = %v, want 12", got)
	}

}

func TestSampleRejectsBackwardsMilestones(t *testing.T) {
	received := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	sample := New(received)
	sample.MarkParsed(received.Add(-time.Millisecond))
	if sample.ParseMilliseconds() != nil {
		t.Fatal("backwards milestones must not produce negative durations")
	}
}
