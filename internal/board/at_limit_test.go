package board

import (
	"context"
	"strings"
	"testing"
	"time"
)

// codex-lead was at its plan limit holding two reviews. Its lead needs their
// threads and a requester-side replacement command without a mailbox scan.
func TestNotifySeatAtLimitListsOpenRequestsAndLiveAlternates(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	now := time.Date(2026, time.December, 10, 2, 40, 0, 0, time.UTC)
	model := Model{Schema: Schema, PublishedAt: now, GeneratedAt: now,
		Stations: []Station{
			{Session: "s1", Handle: "codex-lead", State: StationLimit, Now: []string{"one"}, Wake: StationWake{Live: true}},
			{Session: "s1", Handle: "agy", State: StationWorking, Wake: StationWake{Live: true}},
			{Session: "s1", Handle: "limited-alt", State: StationLimit, Wake: StationWake{Live: true}},
			{Session: "s1", Handle: "off-alt", State: StationOff},
			{Session: "s2", Handle: "wrong-session", State: StationQuiet, Wake: StationWake{Live: true}},
		}, Columns: []ColumnView{{ID: "review", Cards: []Card{{ID: "one", Title: "Reuse checkout"}}}},
		openWork: []openWorkAsk{
			{Key: "review-one", Kind: "review_request", Subject: "Check reuse", Requester: "amit", Thread: "p2p/amit__codex-lead", Opened: now.Add(-7 * time.Minute), Owner: Participant{Session: "s1", Handle: "codex-lead"}},
			{Key: "review-two", Kind: "review_request", Subject: "Check sync", Requester: "amit", Thread: "p2p/amit__codex-lead", Opened: now.Add(-2 * time.Minute), Owner: Participant{Session: "s1", Handle: "codex-lead"}},
			{Key: "other", Kind: "review_request", Subject: "Other seat", Requester: "claude", Thread: "other", Owner: Participant{Session: "s1", Handle: "other"}},
		},
	}
	plan.Now = func() time.Time { return now }
	plan.Projected = func(_ Snapshot, _ time.Time) Model { return model }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(r.calls) != 1 || r.calls[0].argv[5] != "lead" {
		t.Fatalf("report=%+v calls=%+v", report, r.calls)
	}
	text := r.calls[0].body
	for _, want := range []string{
		"p2p/amit__codex-lead", "Check reuse", "Check sync", "requester amit, open 7 min", "requester amit, open 2 min",
		"--refs review-one", "--refs review-two", "--to agy", "--kind review_request", "does not transfer",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("notice does not name %q: %s", want, text)
		}
	}
	for _, rejected := range []string{"limited-alt", "off-alt", "wrong-session", "Other seat", "dispatch move", "settle --"} {
		if strings.Contains(text, rejected) {
			t.Errorf("unsafe or wrong-session advice %q: %s", rejected, text)
		}
	}
}
