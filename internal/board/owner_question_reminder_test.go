package board

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestOwnerQuestionReminderRequiresOptIn(t *testing.T) {
	now := time.Date(2026, 12, 15, 22, 0, 0, 0, time.UTC)
	question := func(opened time.Time) Ask {
		return Ask{Key: "/base#owner-question", Kind: "question", Subject: "Choose a lane", Human: true, Opened: opened}
	}
	problems, err := Check(Model{PublishedAt: now, Asks: []Ask{question(now.Add(-96 * time.Hour))}}, DefaultConfig(), now)
	if err != nil || len(problems) != 0 {
		t.Fatalf("no setting produced reminders: %+v, %v", problems, err)
	}

	cfg := DefaultConfig()
	cfg.OwnerQuestionReminder = 48 * time.Hour
	for _, tc := range []struct {
		name   string
		opened time.Time
		want   int
	}{
		{"before 48 hours", now.Add(-47*time.Hour - 59*time.Minute), 0},
		{"after 48 hours", now.Add(-48*time.Hour - time.Minute), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			problems, err := Check(Model{PublishedAt: now, Asks: []Ask{question(tc.opened)}}, cfg, now)
			if err != nil || len(problems) != tc.want {
				t.Fatalf("problems = %+v, %v; want %d", problems, err, tc.want)
			}
			if tc.want == 1 && (problems[0].Kind != ProblemReplyOverdue || !strings.Contains(problems[0].Text, "reads the thread and follows up")) {
				t.Fatalf("owner reminder = %+v", problems[0])
			}
		})
	}

	explicit := question(now.Add(-96 * time.Hour))
	explicit.ReplyBy = now.Add(time.Hour)
	problems, err = Check(Model{PublishedAt: now, Asks: []Ask{explicit}}, cfg, now)
	if err != nil || len(problems) != 0 {
		t.Fatalf("explicit future deadline was replaced: %+v, %v", problems, err)
	}
	nonOwner := question(now.Add(-96 * time.Hour))
	nonOwner.Human = false
	problems, err = Check(Model{PublishedAt: now, Asks: []Ask{nonOwner}}, cfg, now)
	if err != nil || len(problems) != 0 {
		t.Fatalf("non-owner question received the default: %+v, %v", problems, err)
	}
}

func TestOwnerQuestionReminderUsesExistingNotifyPath(t *testing.T) {
	now := time.Date(2026, 12, 15, 22, 0, 0, 0, time.UTC)
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{reservedHuman}
	plan.Roster = append(plan.Roster, RosterEntry{Session: plan.Session, Handle: reservedHuman, ValidHandle: true})
	plan.Config.OwnerQuestionReminder = 48 * time.Hour
	model := Model{Generation: 1, Schema: Schema, Asks: []Ask{{
		Key: "/base#owner-question", Kind: "question", Subject: "Choose a lane", Human: true,
		From: Participant{Session: "s1", Handle: "lead"}, Owner: Participant{Session: "s1", Handle: reservedHuman},
		Opened: now.Add(-49 * time.Hour),
	}}}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.PublishedAt, model.GeneratedAt = at, at
		return model
	}
	plan.Now = func() time.Time { return now }

	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(report.Problems) != 1 {
		t.Fatalf("notify = %+v, %v", report, report.Err)
	}
	if len(runner.calls) != 1 || runner.calls[0].argv[5] != reservedHuman || !strings.Contains(runner.calls[0].body, "reads the thread and follows up") {
		t.Fatalf("owner calls = %+v", runner.calls)
	}
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 1 {
		t.Fatalf("second notify duplicated the reminder: %+v, calls %+v", report, runner.calls)
	}
}
