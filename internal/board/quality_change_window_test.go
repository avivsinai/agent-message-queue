package board

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Settled tasks after the fixed 48 h window count toward review_due but never
// join current. Incomplete current history is never verified.
func TestReviewRound2FixedWindowEndAndCoverage(t *testing.T) {
	state, started := modelHistoryFixture(t)
	for i := 1; i <= 30; i++ {
		task := fmt.Sprintf("r2-%02d", i)
		minute := 60 * i // tasks 1-20 inside the window
		if i > 20 {
			minute = 50*60 + 10*(i-20) // tasks 21-30 after the 48 h end
		}
		modelHistoryEvent(t, &state, started, "r2-d-"+task, "alpha", "alpha-1", "handoff", minute,
			modelHistoryDelivery(task, strings.Repeat("a", 40), "S"), "task:"+task)
		modelHistoryEvent(t, &state, started, "r2-r-"+task, "alpha", "alpha-lead", "review_response", minute+5,
			modelHistoryReview(task, "pass", 1, false), "task:"+task)
	}
	change := qualityChangeMessage("change", started)
	change.Context["model"] = "model-a"
	state.Messages[change.Key] = change
	now := started.Add(60 * time.Hour)
	report := ModelsReport{}
	if err := state.AttachQualityChange(&report, now); err != nil {
		t.Fatal(err)
	}
	got := report.QualityChange
	if got == nil || !got.ReviewDue || got.TasksSinceStart != 30 || !got.Current.Verified || got.Current.N != 20 {
		t.Fatalf("want due with 30 settled and current n=20 in the fixed window: %+v", got)
	}
	modelHistoryEvent(t, &state, started, "r2-bad-time", "alpha", "alpha-1", "handoff", 61*60,
		modelHistoryDelivery("r2-bad", strings.Repeat("b", 40), "S"), "task:r2-bad")
	bad := state.Messages[state.BaseRoot+"#r2-bad-time"]
	bad.Created = "not-a-time"
	state.Messages[bad.Key] = bad
	report = ModelsReport{}
	if err := state.AttachQualityChange(&report, now); err != nil {
		t.Fatal(err)
	}
	if got := report.QualityChange; got == nil || got.Current.Verified || got.Current.Rate != nil {
		t.Fatalf("incomplete current history was verified: %+v", got)
	}
}
