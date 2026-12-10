package board

import (
	"testing"
	"time"
)

func qualityChangeMessage(id string, started time.Time) Message {
	m := requestMessage(id, "todo", "quality", "alice", []string{"bob"}, "s1", started)
	m.Labels = []string{"quality-change"}
	m.Context = map[string]any{
		"event":          "quality-change",
		"model":          "example/large",
		"miss":           "X1",
		"template":       "templates/coder.md",
		"edit":           "Require a failing test before the fix.",
		"baseline_rate":  0.2,
		"baseline_n":     40,
		"baseline_since": started.Add(-48 * time.Hour).Format(time.RFC3339),
		"baseline_until": started.Format(time.RFC3339),
		"started":        started.Format(time.RFC3339),
		"window_seconds": 172800.0,
	}
	return m
}

func TestOpenQualityChangeFollowsTheTodo(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	opener := qualityChangeMessage("change", started)
	got, err := requestSnapshot(opener).OpenQualityChange()
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.MessageID != "change" || got.Model != "example/large" || got.BaselineN != 40 || !got.Started.Equal(started) {
		t.Fatalf("open change = %+v", got)
	}

	closer := requestMessage("result", "status", "quality", "bob", []string{"alice"}, "s1", started.Add(time.Hour), "change")
	closer.Labels = []string{"done"}
	closer.Context = map[string]any{"event": "quality-change-result", "outcome": "kept", "rate": 0.1, "n": 30}
	got, err = requestSnapshot(opener, closer).OpenQualityChange()
	if err != nil || got != nil {
		t.Fatalf("closed change = %+v, err = %v", got, err)
	}
}

func TestOpenQualityChangeRefusesTwoOpenChanges(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	one := qualityChangeMessage("change-1", started)
	two := qualityChangeMessage("change-2", started.Add(time.Minute))
	if _, err := requestSnapshot(one, two).OpenQualityChange(); err == nil {
		t.Fatal("two open changes were accepted")
	}
}

func TestQualityChangeEvaluation(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	change := qualityChangeMessage("change", started)
	parsed, err := requestSnapshot(change).OpenQualityChange()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		now      time.Time
		metrics  QualityChangeMetrics
		verified bool
		rate     float64
		due      bool
	}{
		{name: "in progress", now: started.Add(2 * time.Hour), metrics: QualityChangeMetrics{WindowUntil: started.Add(14 * 24 * time.Hour), WindowTasks: 24, WindowFindings: 6, WindowComplete: true, TasksSinceStart: 24}},
		{name: "thirty tasks closes the window", now: started.Add(2 * time.Hour), metrics: QualityChangeMetrics{WindowUntil: started.Add(2 * time.Hour), WindowTasks: 30, WindowFindings: 6, WindowComplete: true, TasksSinceStart: 30}, verified: true, rate: 0.2, due: true},
		{name: "unsettled tasks wait", now: started.Add(2 * time.Hour), metrics: QualityChangeMetrics{WindowUntil: started.Add(2 * time.Hour), WindowTasks: 29, WindowFindings: 29, WindowComplete: true, TasksSinceStart: 30, pendingReviews: 1}, due: true},
		{name: "one unsettled task is excluded after grace", now: started.Add(74 * time.Hour), metrics: QualityChangeMetrics{WindowUntil: started.Add(2 * time.Hour), WindowTasks: 29, WindowFindings: 29, WindowComplete: true, TasksSinceStart: 30, pendingReviews: 1}, verified: true, rate: 1, due: true},
		{name: "four unsettled tasks stay unknown", now: started.Add(74 * time.Hour), metrics: QualityChangeMetrics{WindowUntil: started.Add(2 * time.Hour), WindowTasks: 26, WindowFindings: 26, WindowComplete: true, TasksSinceStart: 30, pendingReviews: 4}, due: true},
		{name: "incomplete coverage", now: started.Add(2 * time.Hour), metrics: QualityChangeMetrics{WindowUntil: started.Add(2 * time.Hour), WindowTasks: 30, WindowFindings: 6, TasksSinceStart: 30}, due: true},
		{name: "fourteen days closes the window", now: started.Add(14 * 24 * time.Hour), metrics: QualityChangeMetrics{WindowUntil: started.Add(14 * 24 * time.Hour), WindowTasks: 4, WindowFindings: 1, WindowComplete: true, TasksSinceStart: 4}, verified: true, rate: 0.25, due: true},
		{name: "no measured tasks", now: started.Add(14 * 24 * time.Hour), metrics: QualityChangeMetrics{WindowUntil: started.Add(14 * 24 * time.Hour), WindowComplete: true}, due: true},
		{name: "clock before start", now: started, metrics: QualityChangeMetrics{WindowUntil: started.Add(14 * 24 * time.Hour), WindowComplete: false}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := parsed.Evaluate(test.metrics, test.now)
			if got.Current.Verified != test.verified || got.ReviewDue != test.due || got.Current.N != test.metrics.WindowTasks {
				t.Fatalf("evaluation = %+v", got)
			}
			if test.verified && (got.Current.Rate == nil || *got.Current.Rate != test.rate) {
				t.Fatalf("current rate = %v, want %v", got.Current.Rate, test.rate)
			}
			if test.verified && (!got.Current.Since.Equal(started) || !got.Current.Until.Equal(test.metrics.WindowUntil)) {
				t.Fatalf("current window = [%s, %s)", got.Current.Since, got.Current.Until)
			}
			if !test.verified && got.Current.Rate != nil {
				t.Fatalf("unverified current rate = %v", *got.Current.Rate)
			}
			if test.metrics.pendingReviews == 4 && qualityReviewStatus(got.Current, false) != "unknown (4 tasks not settled)" {
				t.Fatalf("excess unsettled status = %q", qualityReviewStatus(got.Current, false))
			}
		})
	}
}
