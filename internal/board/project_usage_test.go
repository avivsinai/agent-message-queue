package board

import (
	"testing"
	"time"
)

// Regression (agent-message-queue-szmf): audit finding F6 — the 7-day
// window start moved between projection passes while the sums stayed, so
// two views of the same spend claimed different time ranges.
// projectUsage keeps WindowFrom fixed once constructed and stamps WindowTo
// at each projection clock.
func TestProjectUsageKeepsWindowFromFixed(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	t2 := t1.Add(time.Hour)
	seed := &UsageView{
		Fleet: []Usage{
			{Window: "7d", Label: "last 7 d", In: 5, Out: 7},
		},
		Accounts: []AccountUsage{{
			Key:     "claude:home-a",
			Harness: "claude",
			Other: []Usage{
				{Window: "5h", Label: "last 5 h", In: 1},
			},
		}},
	}
	first := projectUsage(seed, t1)
	// First projection opens the window from t1.
	if got, want := first.Fleet[0].WindowFrom, t1.Add(-7*24*time.Hour); !got.Equal(want) {
		t.Fatalf("first projection WindowFrom = %s, want %s", got, want)
	}
	if got, want := first.Fleet[0].WindowTo, t1; !got.Equal(want) {
		t.Fatalf("first projection WindowTo = %s, want %s", got, want)
	}
	if got, want := first.Accounts[0].Other[0].WindowFrom, t1.Add(-5*time.Hour); !got.Equal(want) {
		t.Fatalf("5h WindowFrom = %s, want %s", got, want)
	}
	// Second projection one hour later: sums stay; WindowFrom must not
	// advance. WindowTo advances to t2.
	second := projectUsage(first, t2)
	if got, want := second.Fleet[0].WindowFrom, first.Fleet[0].WindowFrom; !got.Equal(want) {
		t.Errorf("second projection WindowFrom moved: was %s, now %s", first.Fleet[0].WindowFrom, got)
	}
	if got, want := second.Fleet[0].WindowTo, t2; !got.Equal(want) {
		t.Errorf("WindowTo = %s, want %s", got, want)
	}
	// Sums unchanged.
	if second.Fleet[0].In != first.Fleet[0].In || second.Fleet[0].Out != first.Fleet[0].Out {
		t.Errorf("counts mutated: %d/%d vs %d/%d",
			second.Fleet[0].In, second.Fleet[0].Out, first.Fleet[0].In, first.Fleet[0].Out)
	}
}
