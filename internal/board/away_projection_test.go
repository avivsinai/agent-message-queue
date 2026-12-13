package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

func awayOwnerQuestion(id string, created, deadline time.Time, human bool) Message {
	to := []string{reservedHuman}
	if !human {
		to = []string{"worker"}
	}
	message := recordEnvelope(requestMessage(id, format.KindQuestion, "p2p/lead__user", "lead", to, "s1", created))
	message.ReplyBy = deadline.Format(time.RFC3339Nano)
	return message
}

func awayDecision(id string, created time.Time) Message {
	message := decisionViewMessage(id, created, format.DoorTwoWay)
	message.Kind = format.KindDecision
	message.Thread = "p2p/lead__user"
	message.To = []string{reservedHuman}
	message.Copies[0].Agents = []string{"lead", reservedHuman}
	return message
}

func replyOverdue(m Model, now time.Time) bool {
	m.PublishedAt = now
	problems, _ := Check(m, DefaultConfig(), now)
	for _, problem := range problems {
		if problem.Kind == ProblemReplyOverdue && problem.Handle == "" {
			return true
		}
	}
	return false
}

func TestAwayOwnerDeadlinePausesAndResumes(t *testing.T) {
	created := requestNow.Add(-4 * time.Hour)
	originalDeadline := requestNow.Add(-2 * time.Hour)
	question := awayOwnerQuestion("owner-question", created, originalDeadline, true)
	agent := awayOwnerQuestion("agent-question", created, originalDeadline, false)
	period := AwayPeriod{StartedAt: created, Until: requestNow.Add(2 * time.Hour)}
	state := requestSnapshot(question, agent)
	state.AwayPeriods = []AwayPeriod{period}
	model := state.Project(DefaultConfig(), requestNow, "test")
	if replyOverdue(model, requestNow) {
		t.Fatal("away owner question became overdue")
	}
	for _, ask := range model.Asks {
		if ask.Human && !ask.ReplyBy.Equal(requestNow) {
			t.Fatalf("paused owner deadline = %s, want %s", ask.ReplyBy, requestNow)
		}
		if !ask.Human && !ask.ReplyBy.Equal(originalDeadline) {
			t.Fatalf("agent deadline changed: %s", ask.ReplyBy)
		}
	}
	if got := state.Messages[question.Key].ReplyBy; got != originalDeadline.Format(time.RFC3339Nano) {
		t.Fatalf("stored reply_by changed: %s", got)
	}
	later := requestNow.Add(3 * time.Hour)
	if !replyOverdue(state.Project(DefaultConfig(), later, "test"), later) {
		t.Fatal("remaining owner time did not resume after until")
	}
}

func TestAwayDoesNotReviveOverdueOwnerQuestion(t *testing.T) {
	created := requestNow.Add(-6 * time.Hour)
	question := awayOwnerQuestion("already-overdue", created, requestNow.Add(-4*time.Hour), true)
	state := requestSnapshot(question)
	state.AwayPeriods = []AwayPeriod{{StartedAt: requestNow.Add(-2 * time.Hour), Until: requestNow.Add(time.Hour)}}
	model := state.Project(DefaultConfig(), requestNow, "test")
	if !replyOverdue(model, requestNow) {
		t.Fatal("pre-away overdue question was revived")
	}
}

func TestAwayOverruleWindowAndReturnGroup(t *testing.T) {
	created := requestNow.Add(-2 * time.Hour)
	decision := awayDecision("away-decision", created)
	state := requestSnapshot(decision)
	state.AwayPeriods = []AwayPeriod{{StartedAt: created, Until: requestNow.Add(-time.Hour)}}
	cfg := DefaultConfig()
	cfg.DecidedWindow = time.Hour
	model := state.Project(cfg, requestNow, "test")
	if len(model.Inbox.DecidedAway) != 1 || len(model.Inbox.DecidedAway[0].Overrule) != 1 {
		t.Fatalf("return group or overrule missing: %+v", model.Inbox.DecidedAway)
	}
	var html strings.Builder
	if err := WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), "Decided while you were away") {
		t.Fatal("return group missing from HTML")
	}
	later := requestNow.Add(30 * time.Minute)
	model = state.Project(cfg, later, "test")
	if len(model.Inbox.DecidedAway) != 0 || len(model.Inbox.Decided) != 0 {
		t.Fatal("decision remained after its paused overrule window")
	}
}

func TestAwayActiveBandAndRetention(t *testing.T) {
	created := requestNow.Add(-2 * time.Hour)
	decision := awayDecision("active-decision", created)
	question := awayOwnerQuestion("retention-question", created, requestNow.Add(time.Hour), true)
	state := requestSnapshot(decision, question)
	state.AwayPeriods = []AwayPeriod{{StartedAt: created, Until: requestNow.Add(time.Hour)}}
	model := state.Project(DefaultConfig(), requestNow, "test")
	if model.Inbox.AwayUntil == nil || len(model.Inbox.DecidedAway) != 0 || len(model.Inbox.Decided) != 1 {
		t.Fatalf("active away projection = %+v", model.Inbox)
	}
	var html strings.Builder
	if err := WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), "Phone questions still mention you") {
		t.Fatal("active away band does not preserve phone expectations")
	}
	state.AwayPeriods = []AwayPeriod{{StartedAt: requestNow.Add(-10 * time.Hour), Until: requestNow.Add(-9 * time.Hour)}}
	if err := state.retainAwayPeriods(requestNow); err != nil {
		t.Fatal(err)
	}
	if len(state.AwayPeriods) != 0 {
		t.Fatal("ended period older than every clock was retained")
	}
}
