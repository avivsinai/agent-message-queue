package plan

import "testing"

func TestUnknownHoursPreserveOutcomeWithoutZeroDurationSample(t *testing.T) {
	passed := true
	e := readEstimates([]HistoryRow{
		{Kind: Build, Size: Small, Hours: 2},
		{Kind: Build, Size: Small, HoursUnknown: true},
		{Kind: Inspect, Size: Small, Hours: 1, Pass: &passed, Reviewer: "h/s/r"},
		{Kind: Inspect, Size: Small, HoursUnknown: true, Pass: &passed, Reviewer: "h/s/r"},
	})
	if got := e.build[0].n; got != 1 {
		t.Errorf("build duration samples = %d, want 1", got)
	}
	if got := e.review[0].n; got != 1 {
		t.Errorf("review duration samples = %d, want 1", got)
	}
	if got := e.reject["h/s/r"].n; got != 2 {
		t.Errorf("reviewer outcomes = %d, want 2", got)
	}
}
