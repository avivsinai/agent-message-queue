package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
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
	paused := requestNow.Add(4 * time.Hour)
	for _, ask := range model.Asks {
		if ask.Human && !ask.ReplyBy.Equal(paused) {
			t.Fatalf("paused owner deadline = %s, want %s", ask.ReplyBy, paused)
		}
		if !ask.Human && !ask.ReplyBy.Equal(originalDeadline) {
			t.Fatalf("agent deadline changed: %s", ask.ReplyBy)
		}
	}
	stillAway := requestNow.Add(time.Hour)
	if replyOverdue(state.Project(DefaultConfig(), stillAway, "test"), stillAway) {
		t.Fatal("remaining owner time expired during away")
	}
	if got := state.Messages[question.Key].ReplyBy; got != originalDeadline.Format(time.RFC3339Nano) {
		t.Fatalf("stored reply_by changed: %s", got)
	}
	later := requestNow.Add(5 * time.Hour)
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
	if len(model.Inbox.Decided) != 1 || !model.Inbox.Decided[0].Away || len(model.Inbox.Decided[0].Overrule) != 1 {
		t.Fatalf("return group or overrule missing: %+v", model.Inbox.Decided)
	}
	record := model.Inbox.Decided[0]
	if _, _, err := (AnswerRequest{Action: "overrule", Item: record.ID, Option: record.NotTaken[0]}).Select(model.Inbox); err != nil {
		t.Fatalf("away row could not be overruled: %v", err)
	}
	raw, err := json.Marshal(model.Inbox)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "/base#") {
		t.Fatalf("away row exposed a private root: %s", raw)
	}
	var html strings.Builder
	if err := WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), "Decided while you were away") {
		t.Fatal("return group missing from HTML")
	}
	if strings.Contains(html.String(), "/base#") {
		t.Fatal("away HTML exposed a private root")
	}
	later := requestNow.Add(30 * time.Minute)
	model = state.Project(cfg, later, "test")
	if len(model.Inbox.Decided) != 0 {
		t.Fatal("decision remained after its paused overrule window")
	}
}

func TestAwayLongDecisionReachesReturnGroup(t *testing.T) {
	start := requestNow.Add(-72 * time.Hour)
	decision := awayDecision("long-away-decision", start.Add(time.Hour))
	state := requestSnapshot(decision)
	state.AwayPeriods = []AwayPeriod{{StartedAt: start, Until: requestNow.Add(-time.Minute)}}
	model := state.Project(DefaultConfig(), requestNow, "test")
	if len(model.Inbox.Decided) != 1 || !model.Inbox.Decided[0].Away {
		t.Fatalf("long-away decision missing from return group: %+v", model.Inbox.Decided)
	}
	home := readHomePage(model)
	if len(home.Decided) != 1 || home.Decided[0].Kind != "Decided while you were away" || home.DecidedMore != "" {
		t.Fatalf("Home hid the away decision: %+v", home.Decided)
	}
}

// Regression for #2533: indexed decisions and open owner questions must keep
// their paused clocks when a later Watch commit holds only an unrelated row.
func TestAwayRetentionKeepsIndexedClocksAfterIncrementalCommit(t *testing.T) {
	for _, kind := range []string{format.KindDecision, format.KindQuestion} {
		t.Run(kind, func(t *testing.T) {
			store, project := acquisitionTestStore(t)
			ctx := t.Context()
			now := time.Now().UTC()
			created := now.Add(-2 * time.Hour)
			cfg := DefaultConfig()
			cfg.DecidedWindow = time.Hour
			state, err := store.ReadContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			entry := thread.Entry{ID: "indexed-away-" + kind, Thread: "p2p/lead__user", From: "lead", To: []string{"user"}, Kind: kind, Priority: "low", Notify: "passive", Subject: "Pick A", Body: "chose A", Created: created.Format(time.RFC3339Nano), Context: map[string]any{"decision": map[string]any{
				"options": []any{map[string]any{"label": "A"}, map[string]any{"label": "B"}},
				"decided": "A", "door": "two-way",
			}}}
			if kind == format.KindQuestion {
				entry.Priority, entry.Notify, entry.Context = "normal", "", nil
				entry.ReplyBy = now.Add(-time.Hour).Format(time.RFC3339Nano)
			}
			wire, err := json.Marshal(entry)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.saveEvidence(ctx, [][]byte{wire}, nil); err != nil {
				t.Fatal(err)
			}
			message := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(wire))
			message.Copies[0].Agents = []string{"lead", reservedHuman}
			state.Messages[message.Key] = message
			if state.Observations == nil {
				state.Observations = make(map[string]MessageObservation)
			}
			state.Observations[message.Key] = MessageObservation{FirstSeen: created}
			state.AwayPeriods = []AwayPeriod{{StartedAt: created, Until: now.Add(-30 * time.Minute)}}
			state.Input.Config = cfg
			raw, err := snapshotBytes(&state)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			held, err := store.ReadWatchState(ctx, Snapshot{})
			if err != nil {
				t.Fatal(err)
			}
			if len(held.Messages) != 0 {
				t.Fatal("fixture did not use indexed history")
			}
			if _, ok := held.HistoryMeta(message.Key); !ok {
				t.Fatal("indexed message missing before the incremental commit")
			}
			unrelated := thread.Entry{ID: "unrelated-overlay", Thread: "work", From: "builder", To: []string{"lead"}, Kind: "status", Body: "next\n", Created: now.Format(time.RFC3339Nano)}
			unrelatedWire, err := json.Marshal(unrelated)
			if err != nil {
				t.Fatal(err)
			}
			unrelatedMessage := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", unrelated, evidenceDigest(unrelatedWire))
			if _, err := store.PublishWatchPass(ctx, Acquisition{ProjectID: project, Messages: []Message{unrelatedMessage}, Evidence: [][]byte{unrelatedWire}, Input: Input{Config: cfg, Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK}}}}}, held, time.Now); err != nil {
				t.Fatal(err)
			}
			after, err := store.ReadContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(after.AwayPeriods) != 1 {
				t.Fatal("incremental commit dropped the indexed clock's away period")
			}
			model := after.Project(cfg, now, "test")
			if kind == format.KindDecision {
				if len(model.Inbox.Decided) != 1 || model.Inbox.Decided[0].messageKey != message.Key {
					t.Fatalf("indexed decision lost its paused overrule window: %+v", model.Inbox.Decided)
				}
				return
			}
			if replyOverdue(model, now) {
				t.Fatal("indexed owner question became overdue after an unrelated commit")
			}
		})
	}
}

func TestAwaySharedRequestKeepsAgentDeadline(t *testing.T) {
	at := func(hour int) time.Time { return time.Date(2026, 11, 1, hour, 0, 0, 0, time.UTC) }
	question := awayOwnerQuestion("shared-owner-agent", at(9), at(11), true)
	question.To = []string{reservedHuman, "worker"}
	question.Copies[0].Agents = []string{"lead", reservedHuman, "worker"}
	answer := requestMessage("shared-owner-answer", format.KindAnswer, question.Thread, reservedHuman, []string{"lead"}, "s1", at(10), question.ID)
	state := requestSnapshot(question, answer)
	state.AwayPeriods = []AwayPeriod{{StartedAt: at(9), Until: at(13)}}
	view := state.RequestView(at(12))
	for _, list := range [][]Request{view.Recent, view.Older, view.Undated} {
		for _, request := range list {
			if request.Message.ID == question.ID {
				if !request.Open {
					t.Fatal("agent obligation is not open in the regression fixture")
				}
				if !request.ReplyBy.Equal(at(11)) {
					t.Fatalf("shared request moved live agent deadline to %s, want %s", request.ReplyBy, at(11))
				}
				return
			}
		}
	}
	t.Fatal("shared request missing from RequestView")
}

// The agent answered and only the owner's clock is still open, so the shared
// row shows the owner's paused deadline: 2h left at 09:00Z resumes at 13:00Z.
func TestAwaySharedRequestPausesWhenOnlyOwnerOpen(t *testing.T) {
	at := func(hour int) time.Time { return time.Date(2026, 11, 1, hour, 0, 0, 0, time.UTC) }
	question := awayOwnerQuestion("shared-owner-open", at(9), at(11), true)
	question.To = []string{reservedHuman, "worker"}
	question.Copies[0].Agents = []string{"lead", reservedHuman, "worker"}
	answer := requestMessage("shared-worker-answer", format.KindAnswer, question.Thread, "worker", []string{"lead"}, "s1", at(10), question.ID)
	state := requestSnapshot(question, answer)
	state.AwayPeriods = []AwayPeriod{{StartedAt: at(9), Until: at(13)}}
	view := state.RequestView(at(12))
	for _, list := range [][]Request{view.Recent, view.Older, view.Undated} {
		for _, request := range list {
			if request.Message.ID == question.ID {
				if !request.ReplyBy.Equal(at(15)) {
					t.Fatalf("owner-only open shared request deadline = %s, want %s", request.ReplyBy, at(15))
				}
				return
			}
		}
	}
	t.Fatal("shared request missing from RequestView")
}

func TestAwayDoesNotPauseOwnerTodoDeadline(t *testing.T) {
	created := requestNow.Add(-2 * time.Hour)
	original := requestNow
	todo := awayOwnerQuestion("owner-todo-deadline", created, original, true)
	todo.Kind = format.KindTodo
	state := requestSnapshot(todo)
	state.AwayPeriods = []AwayPeriod{{StartedAt: created, Until: created.Add(time.Hour)}}
	model := state.Project(DefaultConfig(), requestNow, "test")
	foundRequest := false
	for _, list := range [][]Request{model.Requests.Recent, model.Requests.Older, model.Requests.Undated} {
		for _, request := range list {
			if request.Message.ID == todo.ID {
				foundRequest = true
				if !request.ReplyBy.Equal(original) {
					t.Fatalf("Requests moved todo deadline to %s, want %s", request.ReplyBy, original)
				}
			}
		}
	}
	if !foundRequest {
		t.Fatal("owner todo missing from Requests")
	}
	foundInbox := false
	for _, item := range model.Inbox.Items {
		if item.Title == todo.Subject {
			foundInbox = true
			if item.ReplyBy == nil || !item.ReplyBy.Equal(original) {
				t.Fatalf("Inbox moved todo deadline to %v, want %s", item.ReplyBy, original)
			}
		}
	}
	if !foundInbox {
		t.Fatal("owner todo missing from Inbox")
	}
	if got := state.Messages[todo.Key].ReplyBy; got != original.Format(time.RFC3339Nano) {
		t.Fatalf("stored todo deadline changed to %s", got)
	}
}

func TestAwayDismissCommitReattachKeepsPausedDeadline(t *testing.T) {
	store, project := acquisitionTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC()
	created := now.Add(-2 * time.Hour)
	original := now
	entry := thread.Entry{ID: "dismissed-away-question", Thread: "p2p/lead__user", From: "lead", To: []string{"user"}, Kind: "question", Subject: "Keep paused", Body: "Choose", Created: created.Format(time.RFC3339Nano), ReplyBy: original.Format(time.RFC3339Nano)}
	wire, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	question := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(wire))
	if err := store.Commit(ctx, Acquisition{ProjectID: project, Messages: []Message{question}, Evidence: [][]byte{wire}, Input: Input{Config: DefaultConfig(), Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK}}}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.update(ctx, func(state *Snapshot) error {
		state.AwayPeriods = []AwayPeriod{{StartedAt: created, Until: created.Add(time.Hour)}}
		state.Tasks["away-task"] = Task{ID: "away-task", Title: "Away task", Authority: "operator", OwnerFact: Item{Title: "Away task", State: StateRequested}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Apply(ctx, OwnerAction{Kind: "dismiss", MessageKey: question.Key, AnyKind: true}); err != nil {
		t.Fatal(err)
	}
	unrelated := thread.Entry{ID: "dismiss-commit-overlay", Thread: "work", From: "builder", To: []string{"lead"}, Kind: "status", Body: "next\n", Created: now.Format(time.RFC3339Nano)}
	unrelatedWire, err := json.Marshal(unrelated)
	if err != nil {
		t.Fatal(err)
	}
	unrelatedMessage := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", unrelated, evidenceDigest(unrelatedWire))
	if err := store.Commit(ctx, Acquisition{ProjectID: project, Messages: []Message{unrelatedMessage}, Evidence: [][]byte{unrelatedWire}, Input: Input{Config: DefaultConfig(), Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK}}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Apply(ctx, OwnerAction{Kind: "attach", TaskID: "away-task", MessageKey: question.Key}); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.AwayPeriods) != 1 {
		t.Fatal("dismiss and commit dropped the open question's away period")
	}
	model := state.Project(DefaultConfig(), now, "test")
	paused := original.Add(time.Hour)
	found := false
	for _, list := range [][]Request{model.Requests.Recent, model.Requests.Older, model.Requests.Undated} {
		for _, request := range list {
			if request.Message.ID == question.ID {
				found = true
				if !request.ReplyBy.Equal(paused) {
					t.Fatalf("reattached question deadline = %s, want paused %s", request.ReplyBy, paused)
				}
			}
		}
	}
	if !found {
		t.Fatal("reattached question missing from Requests")
	}
	foundInbox := false
	for _, item := range model.Inbox.Items {
		if item.Title == entry.Subject {
			foundInbox = true
			if item.ReplyBy == nil || !item.ReplyBy.Equal(paused) {
				t.Fatalf("reattached Inbox deadline = %v, want paused %s", item.ReplyBy, paused)
			}
		}
	}
	if !foundInbox {
		t.Fatal("reattached question missing from Inbox")
	}
}

func TestAwayRetentionDropsPeriodsOutsideStaleQuestion(t *testing.T) {
	for _, withDeadline := range []bool{true, false} {
		created := requestNow.Add(-30 * 24 * time.Hour)
		question := awayOwnerQuestion("stale-question", created, created.Add(time.Hour), true)
		if !withDeadline {
			question.ReplyBy = ""
		}
		state := requestSnapshot(question)
		for i := range maxAwayPeriods {
			start := requestNow.Add(time.Duration(i-maxAwayPeriods-1) * time.Hour)
			state.AwayPeriods = append(state.AwayPeriods, AwayPeriod{StartedAt: start, Until: start.Add(time.Hour)})
		}
		if err := state.retainAwayPeriods(t.Context(), requestNow); err != nil {
			t.Fatal(err)
		}
		if len(state.AwayPeriods) != 0 {
			t.Fatalf("withDeadline=%v retained %d irrelevant periods", withDeadline, len(state.AwayPeriods))
		}
		state.AwayPeriods = append(state.AwayPeriods, AwayPeriod{StartedAt: requestNow.Add(-time.Minute), Until: requestNow.Add(time.Hour)})
		if err := state.validateAwayPeriods(); err != nil {
			t.Fatalf("next away period remains blocked: %v", err)
		}
	}
}

func TestAwayRetentionKeepsOpenQuestionPeriod(t *testing.T) {
	created := requestNow.Add(-3 * time.Hour)
	question := awayOwnerQuestion("retained-question", created, requestNow.Add(7*time.Hour), true)
	state := requestSnapshot(question)
	state.AwayPeriods = []AwayPeriod{{StartedAt: created.Add(time.Hour), Until: created.Add(2 * time.Hour)}}
	before := state.Project(DefaultConfig(), requestNow, "test")
	if err := state.retainAwayPeriods(t.Context(), requestNow); err != nil {
		t.Fatal(err)
	}
	after := state.Project(DefaultConfig(), requestNow, "test")
	if len(state.AwayPeriods) != 1 || before.Asks[0].ReplyBy != after.Asks[0].ReplyBy {
		t.Fatal("retention changed a live owner deadline")
	}
}

func TestAwayRetentionKeepsEndedDecisionOverlap(t *testing.T) {
	created := requestNow.Add(-10 * time.Hour)
	decision := awayDecision("ended-overlap-decision", created)
	state := requestSnapshot(decision)
	state.Input.Config = DefaultConfig()
	state.AwayPeriods = []AwayPeriod{{StartedAt: created.Add(time.Hour), Until: created.Add(2 * time.Hour)}}
	if err := state.retainAwayPeriods(t.Context(), requestNow); err != nil {
		t.Fatal(err)
	}
	if len(state.AwayPeriods) != 1 {
		t.Fatal("retention dropped an ended away period that paused a live decision")
	}
}

func TestAwayRetentionUsesDefaultDecisionWindow(t *testing.T) {
	created := requestNow.Add(-10 * time.Hour)
	decision := awayDecision("configured-window-decision", created)
	state := requestSnapshot(decision)
	state.Input.Config = DefaultConfig()
	state.Input.Config.DecidedWindow = 0
	state.AwayPeriods = []AwayPeriod{{StartedAt: created.Add(-time.Hour), Until: created.Add(time.Hour)}}
	if err := state.retainAwayPeriods(t.Context(), requestNow); err != nil {
		t.Fatal(err)
	}
	if len(state.AwayPeriods) != 1 {
		t.Fatal("retention ignored the default decision window")
	}
}

func TestAwayRetentionDoesNotAliasHeldSnapshot(t *testing.T) {
	old := AwayPeriod{StartedAt: requestNow.Add(-10 * time.Hour), Until: requestNow.Add(-9 * time.Hour)}
	live := AwayPeriod{StartedAt: requestNow.Add(-time.Hour), Until: requestNow.Add(time.Hour)}
	held := requestSnapshot()
	held.AwayPeriods = []AwayPeriod{old, live}
	copyState := held.acquisitionCopy()
	copyState.AwayPeriods[0].StartedAt = old.StartedAt.Add(time.Minute)
	if !held.AwayPeriods[0].StartedAt.Equal(old.StartedAt) {
		t.Fatal("acquisition copy aliased the source period")
	}
	copyState.AwayPeriods[0].StartedAt = old.StartedAt
	if err := copyState.retainAwayPeriods(t.Context(), requestNow); err != nil {
		t.Fatal(err)
	}
	if !held.AwayPeriods[0].StartedAt.Equal(old.StartedAt) || held.validateAwayPeriods() != nil {
		t.Fatalf("held snapshot was rewritten: %+v", held.AwayPeriods)
	}
	copyState.AwayPeriods[0].Until = requestNow.Add(2 * time.Hour)
	if !held.AwayPeriods[1].Until.Equal(live.Until) {
		t.Fatal("acquisition copy aliased a live away period")
	}
	shallow := held
	if err := shallow.retainAwayPeriods(t.Context(), requestNow); err != nil {
		t.Fatal(err)
	}
	if !held.AwayPeriods[0].StartedAt.Equal(old.StartedAt) || held.validateAwayPeriods() != nil {
		t.Fatalf("retention reused the source array: %+v", held.AwayPeriods)
	}
}

func TestAwayLeavesRulingAndRequestsDeadlinesConsistent(t *testing.T) {
	created := requestNow.Add(-4 * time.Hour)
	original := requestNow.Add(-time.Hour)
	ruling := awayOwnerQuestion("ruling", created, original, true)
	ruling.Labels = []string{"ruling"}
	question := awayOwnerQuestion("request-question", created, original, true)
	state := requestSnapshot(ruling, question)
	state.AwayPeriods = []AwayPeriod{{StartedAt: created, Until: requestNow.Add(2 * time.Hour)}}
	model := state.Project(DefaultConfig(), requestNow, "test")
	for _, item := range model.Inbox.Items {
		if item.Title == "subject ruling" && item.ReplyBy != nil && !item.ReplyBy.Equal(original) {
			t.Fatalf("ruling default moved to %s", item.ReplyBy)
		}
	}
	found := false
	for _, list := range [][]Request{model.Requests.Recent, model.Requests.Older, model.Requests.Undated} {
		for _, request := range list {
			if request.Message.ID == "ruling" && !request.ReplyBy.Equal(original) {
				t.Fatalf("Requests moved ruling default to %s", request.ReplyBy)
			}
			if request.Message.ID == "request-question" {
				found = true
				if request.ReplyBy.Before(requestNow) {
					t.Fatalf("Requests shows paused question overdue at %s", request.ReplyBy)
				}
			}
		}
	}
	if !found {
		t.Fatal("owner question missing from Requests")
	}
}

func TestAwayActiveBandAndRetention(t *testing.T) {
	created := requestNow.Add(-2 * time.Hour)
	decision := awayDecision("active-decision", created)
	question := awayOwnerQuestion("retention-question", created, requestNow.Add(time.Hour), true)
	state := requestSnapshot(decision, question)
	awayStart := created.Add(123456789 * time.Nanosecond)
	awayUntil := requestNow.Add(time.Hour).Add(234567891 * time.Nanosecond)
	state.AwayPeriods = []AwayPeriod{{ID: "away-rendered-id", StartedAt: awayStart, Until: awayUntil}}
	model := state.Project(DefaultConfig(), requestNow, "test")
	if model.Inbox.AwayUntil == nil || len(model.Inbox.Decided) != 1 || model.Inbox.Decided[0].Away {
		t.Fatalf("active away projection = %+v", model.Inbox)
	}
	var html strings.Builder
	if err := writeLiveHTML(&html, model, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), "Phone questions still mention you") {
		t.Fatal("active away band does not preserve phone expectations")
	}
	if !strings.Contains(html.String(), `data-away-id="away-rendered-id"`) {
		t.Fatal("return control lost the server-assigned period id")
	}
	state.AwayPeriods = []AwayPeriod{{StartedAt: requestNow.Add(-10 * time.Hour), Until: requestNow.Add(-9 * time.Hour)}}
	if err := state.retainAwayPeriods(t.Context(), requestNow); err != nil {
		t.Fatal(err)
	}
	if len(state.AwayPeriods) != 0 {
		t.Fatal("ended period older than every clock was retained")
	}
}
