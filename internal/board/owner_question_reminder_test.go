package board

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestOwnerQuestionReminderRequiresOptIn(t *testing.T) {
	now := time.Date(2026, 12, 15, 22, 0, 0, 0, time.UTC)
	question := func(opened time.Time) Message {
		return requestMessage("owner-question", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", opened)
	}
	check := func(message Message, cfg Config, at time.Time) []Problem {
		t.Helper()
		state := requestSnapshot(message)
		state.Input.Config = cfg
		model := state.Project(cfg, at, "test")
		model.PublishedAt = at
		problems, err := Check(model, cfg, at)
		if err != nil {
			t.Fatal(err)
		}
		return problems
	}
	if problems := check(question(now.Add(-96*time.Hour)), DefaultConfig(), now); len(problems) != 0 {
		t.Fatalf("no setting produced reminders: %+v", problems)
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
			problems := check(question(tc.opened), cfg, now)
			if len(problems) != tc.want {
				t.Fatalf("problems = %+v; want %d", problems, tc.want)
			}
			if tc.want == 1 && (problems[0].Kind != ProblemReplyOverdue || !strings.Contains(problems[0].Text, "was due 1 min ago;")) {
				t.Fatalf("owner reminder = %+v", problems[0])
			}
		})
	}

	explicit := question(now.Add(-96 * time.Hour))
	explicit.ReplyBy = now.Add(time.Hour).Format(time.RFC3339Nano)
	if problems := check(explicit, cfg, now); len(problems) != 0 {
		t.Fatalf("explicit future deadline was replaced: %+v", problems)
	}
	nonOwner := question(now.Add(-96 * time.Hour))
	nonOwner.To = []string{"worker"}
	nonOwner.Copies[0].Agents = []string{"lead", "worker"}
	if problems := check(nonOwner, cfg, now); len(problems) != 0 {
		t.Fatalf("non-owner question received the default: %+v", problems)
	}
	ruling := question(now.Add(-96 * time.Hour))
	ruling.Labels = []string{"ruling"}
	if problems := check(ruling, cfg, now); len(problems) != 0 {
		t.Fatalf("ruling without a deadline received the default: %+v", problems)
	}
	permissionLearning := question(now.Add(-96 * time.Hour))
	permissionLearning.Labels = []string{"permlearn"}
	if problems := check(permissionLearning, cfg, now); len(problems) != 0 {
		t.Fatalf("permission-learning question received the default: %+v", problems)
	}
}

func TestOwnerQuestionReminderAwayPauseSurvivesFullWrite(t *testing.T) {
	now := time.Date(2026, 12, 15, 22, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	cfg.OwnerQuestionReminder = 48 * time.Hour
	question := requestMessage("owner-question", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", now.Add(-49*time.Hour))
	state := requestSnapshot(question)
	state.Input.Config = cfg
	state.AwayPeriods = []AwayPeriod{{StartedAt: now.Add(-2 * time.Hour), Until: now.Add(time.Hour)}}
	model := state.Project(cfg, now, "test")
	if len(model.Asks) != 1 || !model.Asks[0].reminderBy.Equal(now.Add(2*time.Hour)) {
		t.Fatalf("paused reminder = %+v, want %s", model.Asks, now.Add(2*time.Hour))
	}
	model.PublishedAt = now
	if problems, err := Check(model, cfg, now); err != nil || len(problems) != 0 {
		t.Fatalf("away reminder fired: %+v, %v", problems, err)
	}
	if err := state.retainAwayPeriods(t.Context(), now.Add(90*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(state.AwayPeriods) != 1 {
		t.Fatal("ended away period needed by the reminder was dropped")
	}
	later := now.Add(2*time.Hour + time.Minute)
	model = state.Project(cfg, later, "test")
	model.PublishedAt = later
	if problems, err := Check(model, cfg, later); err != nil || len(problems) != 1 {
		t.Fatalf("reminder did not resume after away: %+v, %v", problems, err)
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
		Opened: now.Add(-49 * time.Hour), reminderBy: now.Add(-time.Minute),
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
