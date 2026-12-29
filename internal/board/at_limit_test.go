package board

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// codex-lead was at its plan limit holding two reviews. Its lead needs their
// requests and a requester-side replacement command without a mailbox scan.
func TestNotifySeatAtLimitListsOpenRequestsAndLiveAlternates(t *testing.T) {
	store := noticeStore(t)
	plan, r := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	now := time.Date(2026, time.December, 10, 2, 40, 0, 0, time.UTC)
	model := Model{Schema: Schema, PublishedAt: now, GeneratedAt: now,
		Stations: []Station{
			{Session: "s1", Handle: "codex-lead", State: StationLimit, Now: []string{"one"}, Wake: StationWake{Live: true}},
			{Session: "s1", Handle: "agy", State: StationWorking, Wake: StationWake{Live: true}},
			{Session: "s1", Handle: "amit", State: StationWorking, Wake: StationWake{Live: true}},
			{Session: "s1", Handle: "limited-alt", State: StationLimit, Wake: StationWake{Live: true}},
			{Session: "s1", Handle: "off-alt", State: StationOff},
			{Session: "s2", Handle: "wrong-session", State: StationQuiet, Wake: StationWake{Live: true}},
		}, Columns: []ColumnView{{ID: "review", Cards: []Card{{ID: "one", Title: "Reuse checkout"}}}},
		openWork: []openWorkAsk{
			{Key: "/base#review-one", Kind: "review_request", Subject: "Check reuse", Requester: "amit", Thread: "p2p/amit__codex-lead", Opened: now.Add(-7 * time.Minute), Owner: Participant{Session: "s1", Handle: "codex-lead"}},
			{Key: "/base#review-two", Kind: "review_request", Subject: "Check sync", Requester: "amit", Thread: "topic/reviews", Opened: now.Add(-2 * time.Minute), Owner: Participant{Session: "s1", Handle: "codex-lead"}},
			{Key: "/base#other", Kind: "review_request", Subject: "Other seat", Requester: "claude", Thread: "other", Owner: Participant{Session: "s1", Handle: "other"}},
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
		`"p2p/amit__codex-lead"`, "topic/reviews", "Check reuse", "Check sync", "requester \"amit\", open 7 min", "requester \"amit\", open 2 min",
		"--refs review-one", "--refs review-two", "--to agy", "--kind review_request", "--thread topic/reviews", "does not transfer or close",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("notice does not name %q: %s", want, text)
		}
	}
	for _, rejected := range []string{"/base", "limited-alt", "off-alt", "wrong-session", "Other seat", "dispatch move", "settle --", "--me amit --to amit", "--thread p2p/", "closed its prior obligation"} {
		if strings.Contains(text, rejected) {
			t.Errorf("unsafe or wrong-session advice %q: %s", rejected, text)
		}
	}
}

func TestNotifySeatAtLimitOpenRequestFallbackAndCardOnly(t *testing.T) {
	now := time.Date(2026, time.December, 10, 2, 40, 0, 0, time.UTC)
	limited := Problem{Session: "s1", Handle: "reviewer"}
	detail := openWorkAsk{Key: "/base#review-one", Kind: "review_request", Subject: "Check reuse", Requester: "amit", Thread: "p2p/amit__reviewer", Opened: now.Add(-7 * time.Minute), Owner: Participant{Session: "s1", Handle: "reviewer"}}
	body := atLimitOpenWorkNotice("at limit", Model{openWork: []openWorkAsk{detail}}, limited, now, "floor")
	if !strings.Contains(body, "Check reuse") || !strings.Contains(body, "No live same-session alternate") || !strings.Contains(body, "--owed-by reviewer") || strings.Contains(body, "--to") {
		t.Fatalf("request facts disappeared without alternates: %q", body)
	}
	body = atLimitOpenWorkNotice("at limit", Model{Stations: []Station{{Session: "s1", Handle: "amit", State: StationWorking, Wake: StationWake{Live: true}}}, openWork: []openWorkAsk{detail}}, limited, now, "floor")
	if !strings.Contains(body, "Check reuse") || !strings.Contains(body, "No live same-session alternate") || strings.Contains(body, "--to amit") {
		t.Fatalf("requester treated as its own alternate: %q", body)
	}
	if got := atLimitOpenWorkNotice("at limit", Model{}, limited, now, "floor"); got != "at limit" {
		t.Fatalf("card-only notice gained dangling request text: %q", got)
	}
}

func TestCheckSeatAtLimitWithoutCardsListsOpenWork(t *testing.T) {
	now := time.Date(2026, time.December, 10, 2, 40, 0, 0, time.UTC)
	m := Model{PublishedAt: now, GeneratedAt: now, Stations: []Station{{Session: "s1", Handle: "reviewer", State: StationLimit}}, openWork: []openWorkAsk{{Key: "/base#review-one", Kind: "review_request", Owner: Participant{Session: "s1", Handle: "reviewer"}}}}
	problems, err := Check(m, DefaultConfig(), now)
	if err != nil || len(problems) != 1 || problems[0].Kind != ProblemSeatAtLimit || problems[0].Text != "s1/reviewer is at its plan limit and owes 1 open request(s)" {
		t.Fatalf("problems=%+v err=%v", problems, err)
	}
}

// Seen live: the lead got the limit notice but had to read the seat's terminal
// to learn when it could continue.
func TestSeatAtLimitNoticeGivesTheKnownReset(t *testing.T) {
	now := time.Date(2026, time.December, 28, 17, 40, 0, 0, time.UTC)
	resets := now.Add(4 * time.Hour)
	m := Model{PublishedAt: now, GeneratedAt: now, Stations: []Station{{Session: "s1", Handle: "builder", State: StationLimit, Now: []string{"one"}, Limit: &usage.Limit{Kind: "reached", ResetsAt: &resets}}}}
	problems, err := Check(m, DefaultConfig(), now)
	want := "s1/builder is at its plan limit (resets " + resets.Local().Format("15:04") + ") and owns 1 current card(s), first: one"
	if err != nil || len(problems) != 1 || problems[0].Text != want {
		t.Fatalf("problems=%+v err=%v, want %q", problems, err, want)
	}
}
