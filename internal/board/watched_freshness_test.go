package board

import (
	"testing"
	"time"
)

// A confirmation must never rename an older measurement or another
// generation's publication as the newly confirmed evidence.
func TestConfirmationRejectsAnOlderOrDifferentPublication(t *testing.T) {
	published := time.Date(2026, time.November, 29, 10, 0, 0, 0, time.UTC)
	state := Snapshot{Generation: 7, PublishedAt: published, Input: Input{Now: published}}
	for _, stamp := range []Freshness{
		{Generation: 6, At: published.Add(time.Minute)},
		{Generation: 7, At: published.Add(-time.Second)},
		{Generation: 0, At: published},
	} {
		if got := state.SourceObservedAt(stamp); !got.Equal(published) {
			t.Fatalf("invalid stamp %#v renamed the measurement to %s", stamp, got)
		}
		if err := CheckFreshnessAt(state, Config{LivenessWindow: 90 * time.Second}, published.Add(2*time.Minute), stamp); err == nil {
			t.Fatalf("invalid stamp %#v confirmed a stale publication", stamp)
		}
	}
}

func TestUnpublishedSnapshotsDoNotShareRequestMemory(t *testing.T) {
	memo := NewRequestMemo()
	state := Snapshot{}
	state.requestIndexFor(memo)
	memo.digest(Snapshot{}, "token", func() string { return "one" })
	if got := memo.digest(Snapshot{}, "token", func() string { return "two" }); got != "two" {
		t.Fatalf("unpublished snapshot retained token %q", got)
	}
	if memo.index != nil {
		t.Fatal("unpublished snapshot retained a parsed request index")
	}
}
