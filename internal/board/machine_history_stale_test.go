package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func TestMachineHistoryHealthyPublicationWithinCadence(t *testing.T) {
	view := machineHistoryFixture(t)
	model := WithMachineHistorySnapshot(Model{labelKey: testLabelKey, GeneratedAt: view.SourceTime.Add(10 * time.Minute), UsageState: "ready"}, &view)
	model = WithMachineHistoryPublication(model, view.SourceTime.Add(5*time.Minute), "")
	history := machineHistoryFields(model)
	if history.Stale || history.PublishedAgeSeconds == nil || *history.PublishedAgeSeconds != 300 {
		t.Fatalf("healthy idle publication = %+v", history)
	}
	html := renderedMachineHistory(t, model)
	for _, unwanted := range []string{"STALE", "The newest usage history update failed", "The usage history is late", "Cause: ."} {
		if strings.Contains(html, unwanted) {
			t.Fatalf("healthy idle publication shows %q", unwanted)
		}
	}
	if !strings.Contains(html, "Usage 5 min old.") {
		t.Fatal("healthy publication age is missing")
	}
	if history.SourceTime == nil || !history.SourceTime.Equal(view.SourceTime.Add(5*time.Minute)) || history.To == nil || !history.To.Equal(view.SourceTime.Add(5*time.Minute)) {
		t.Fatalf("healthy publication did not advance the history window: %+v", history)
	}
}

func TestMachineHistoryReadFailureKeepsDocumentWindow(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	document := usage.HistoryViewSnapshot{Schema: usage.HistoryViewSchema, SourceTime: now.Add(-2 * time.Hour), Pass: completeHistoryPass(now.Add(-2 * time.Hour))}
	model := WithMachineHistorySnapshot(Model{labelKey: testLabelKey, GeneratedAt: now, UsageState: "ready"}, &document)
	model = WithMachineHistoryStatus(model, true, true)
	model = WithMachineHistoryPublication(model, now.Add(-time.Minute), "")
	history := machineHistoryFields(model)
	if history.To == nil || !history.To.Equal(document.SourceTime) || history.PublishedAgeSeconds == nil || *history.PublishedAgeSeconds != 7200 {
		t.Fatalf("healthy publication replaced a failed document window: %+v", history)
	}
}

func TestMachineHistoryPublicationReachesHTMLAndText(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cost := 3.5
	document := usage.HistoryViewSnapshot{Schema: usage.HistoryViewSchema, SourceTime: now.Add(-time.Minute),
		Merge: usage.HistoryMerge{Stats: usage.HistoryMergeStats{Revision: 9, CacheHit: true}, Buckets: []usage.HistoryBucket{{
			Time: now.Add(-time.Minute), Model: "demo", Harness: "pi", Counts: usage.Counts{In: 129_000, Cost: &cost}, CostKind: usage.ListPrice,
		}}}, Pass: completeHistoryPass(now)}
	model := WithMachineHistorySnapshot(Model{labelKey: testLabelKey, GeneratedAt: now}, &document)
	model = WithMachineHistoryPublication(model, now.Add(-21*time.Minute), "")
	history := machineHistoryFields(model)
	if !history.Stale || history.State != "stale" || history.PublishedAgeSeconds == nil || *history.PublishedAgeSeconds != 1260 {
		t.Fatalf("overdue publication = %+v", history)
	}
	var text strings.Builder
	writeMachineHistory(&text, history)
	if !strings.Contains(text.String(), "Usage 21 min old, STALE") || strings.Contains(text.String(), "Errors: .") {
		t.Fatalf("text publication age = %q", text.String())
	}
	html := renderedMachineHistory(t, model)
	// The page says the cause in plain words and its times as "Dec 9, 11:39", never ISO.
	if !strings.Contains(html, "Usage 21 min old, STALE.") || !strings.Contains(html, "$3.50") ||
		!strings.Contains(html, "The usage history is late: no update came within twice the usual time.") ||
		!strings.Contains(html, "Last update attempt: "+now.Add(-21*time.Minute).Local().Format("Jan 2, 15:04")+".") || strings.Contains(html, "T11:39:00Z") ||
		strings.Contains(html, "The newest usage history update failed.") || strings.Contains(html, "Cause: .") {
		t.Fatal("HTML did not keep verified data beside the exact overdue age and cause")
	}
	model = WithMachineHistoryPublication(model, now.Add(-10*time.Second), "history_write")
	history = machineHistoryFields(model)
	if history.PublishedAt == nil || !history.PublishedAt.Equal(now.Add(-10*time.Second)) {
		t.Fatalf("failed write must retain its attempt time: %v", history.PublishedAt)
	}
	html = renderedMachineHistory(t, model)
	if !strings.Contains(html, "Usage 60 s old, STALE.") || strings.Contains(html, "Usage 10 s old") ||
		!strings.Contains(html, "The newest usage history update failed: the history could not be saved.") ||
		!strings.Contains(html, "Last update attempt: "+now.Add(-10*time.Second).Local().Format("Jan 2, 15:04")+".") ||
		!strings.Contains(html, "Cause: the history could not be saved.") || strings.Contains(html, "history_write") || strings.Contains(html, "The usage history is late") {
		t.Fatalf("write failure must show source-data age, its attempt time and its exact cause: history=%+v page=%+v", history, buildMachineHistoryPage(model))
	}
	oldDocument := document
	oldDocument.SourceTime = now.Add(-40 * time.Minute)
	model = WithMachineHistorySnapshot(Model{labelKey: testLabelKey, GeneratedAt: now, UsageState: "ready"}, &oldDocument)
	model = WithMachineHistoryPublication(model, now.Add(-10*time.Second), "history_write")
	history = machineHistoryFields(model)
	if history.PublishedAgeSeconds == nil || *history.PublishedAgeSeconds != 2400 || history.PublishedAt == nil || !history.PublishedAt.Equal(now.Add(-10*time.Second)) {
		t.Fatalf("failed write confused data age with attempt time: %+v", history)
	}
	if history.To == nil || !history.To.Equal(oldDocument.SourceTime) {
		t.Fatalf("failed write advanced the history window: %+v", history)
	}
	if html = renderedMachineHistory(t, model); !strings.Contains(html, "Usage 40 min old, STALE.") {
		t.Fatalf("failed write did not use the retained data age: %s", html)
	}
	model = WithMachineHistoryPublication(model, now, "")
	history = machineHistoryFields(model)
	if history.Stale || history.PublicationErrorCode != "" || history.State != "last complete" {
		t.Fatalf("fresh publication retained stale state: %+v", history)
	}
	if history.PublishedAt == nil || !history.PublishedAt.Equal(now) {
		t.Fatalf("publication timestamp was not refreshed: %+v", history.PublishedAt)
	}
	if history.To == nil || !history.To.Equal(now) {
		t.Fatalf("healthy recovery did not advance the window: %+v", history)
	}
	withoutCache := WithMachineHistoryStatus(Model{labelKey: testLabelKey, GeneratedAt: now, UsageState: "ready"}, true, true)
	withoutCache = WithMachineHistoryPublication(withoutCache, now.Add(-3*time.Minute), "history_write")
	html = renderedMachineHistory(t, withoutCache)
	// Review of the Usage page: the history folds lacked the class of the
	// other folds. page.js keeps the open state of an .item-details with an id.
	if !strings.Contains(html, `<details class="usage-disclosure usage-details item-details" id="history-status">`) || !strings.Contains(html, "The newest usage history update failed: the history could not be saved.") {
		t.Fatal("a write failure without retained data must still expose its cause")
	}
	if strings.Contains(html, "$0.00") || strings.Contains(html, "0 tokens") {
		t.Fatal("a write failure without retained data fabricated a zero total")
	}
}

// Review of agent-message-queue-x709: with no saved history, the time of an old
// publication attempt was shown as the age of usage data.
func TestMachineHistoryUnsavedShowsNoUsageAge(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	model := WithMachineHistoryPublication(Model{labelKey: testLabelKey, GeneratedAt: now}, now.Add(-30*time.Minute), "")
	page := buildMachineHistoryPage(model)
	if attempt := "Last update attempt: " + pageTime(now.Add(-30*time.Minute)) + "."; page.Age != "" || page.Source != attempt {
		t.Fatalf("page age = %q, source = %q, want no age and %q", page.Age, page.Source, attempt)
	}
}
