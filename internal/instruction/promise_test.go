package instruction

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func promiseTestAction(operation, actor, instructionID, expected string, number int) Action {
	action := newTestAction(operation, actor, instructionID)
	action.ExpectedID = expected
	action.Promise = number
	action.Created = action.Created.Add(3 * time.Minute)
	return action
}

func TestPromiseLifecycleProjection(t *testing.T) {
	root, input, _, promoted := promotedFixture(t, "lead", "lead")
	add := promiseTestAction(ActionPromiseAdd, "lead", input.EventID, promoted.CurrentID, 1)
	add.Due = "2026-12-16T18:00:00Z"
	add.Trigger = "after review"
	add.Reason = "deliver the exact result"
	add.MessageID = derivedID(t, add)
	writeActionHistory(t, root, add)
	current := add.MessageID
	// The reader stores the third escalation ID without requiring a question record.
	for number, escalation := range []string{"", "", "owner-question"} {
		redate := promiseTestAction(ActionPromiseRedate, "lead", input.EventID, current, 1)
		redate.MessageID = "zz-promise-redate-" + string(rune('1'+number))
		redate.Due = time.Date(2026, 12, 17+number, 18, 0, 0, 0, time.UTC).Format(time.RFC3339)
		redate.Reason = "the dependency moved"
		redate.EscalationID = escalation
		redate.Created = redate.Created.Add(time.Duration(number+1) * time.Minute)
		writeActionHistory(t, root, redate)
		current = redate.MessageID
	}
	closePromise := promiseTestAction(ActionPromiseClose, "lead", input.EventID, current, 1)
	closePromise.Created = closePromise.Created.Add(10 * time.Minute)
	closePromise.Reason = "delivered"
	closePromise.MessageID = derivedID(t, closePromise)
	writeActionHistory(t, root, closePromise)
	_, lifecycle, err := Project(root, root.Base(), input.EventID)
	if err != nil {
		t.Fatal(err)
	}
	if lifecycle.CurrentID != closePromise.MessageID || len(lifecycle.Promises) != 1 {
		t.Fatalf("promise lifecycle = %#v", lifecycle)
	}
	promise := lifecycle.Promises[0]
	if promise.Number != 1 || promise.Text != add.Reason || promise.Trigger != add.Trigger || promise.State != PromiseStateDone ||
		promise.Due != "2026-12-19T18:00:00Z" || promise.ClosedAt == "" || promise.CloseReason != "delivered" || len(promise.History) != 3 {
		t.Fatalf("promise projection = %#v", promise)
	}
	if promise.History[0].PreviousDue != add.Due || promise.History[2].EscalationID != "owner-question" {
		t.Fatalf("promise history = %#v", promise.History)
	}
}

func TestPromiseThirdRedateRequiresEscalation(t *testing.T) {
	root, input, _, promoted := promotedFixture(t, "lead", "lead")
	add := promiseTestAction(ActionPromiseAdd, "lead", input.EventID, promoted.CurrentID, 1)
	add.Due = "2026-12-16T18:00:00Z"
	add.Reason = "deliver"
	add.MessageID = derivedID(t, add)
	writeActionHistory(t, root, add)
	current := add.MessageID
	for number := 0; number < 3; number++ {
		redate := promiseTestAction(ActionPromiseRedate, "lead", input.EventID, current, 1)
		redate.MessageID = "zz-promise-redate-" + string(rune('1'+number))
		redate.Due = "2026-12-17T18:00:00Z"
		redate.Reason = "moved"
		redate.Created = redate.Created.Add(time.Duration(number+1) * time.Minute)
		writeActionHistory(t, root, redate)
		current = redate.MessageID
	}
	// The third re-date must name an escalation question.
	if _, _, err := Project(root, root.Base(), input.EventID); !errors.Is(err, ErrConflict) {
		t.Fatalf("third re-date without escalation = %v", err)
	}
}

func TestPromiseActionConflictsWriteNothing(t *testing.T) {
	base := Lifecycle{State: StateOpen, PromotionID: "promote", CurrentID: "current", Assignee: "lead",
		Promises: []Promise{{Number: 1, Text: "deliver", State: PromiseStateOpen, Due: "2026-12-16T18:00:00Z"}}}
	for name, mutate := range map[string]func(*Action, *Lifecycle){
		"stale expected ID": func(action *Action, _ *Lifecycle) { action.ExpectedID = "stale" },
		"wrong actor":       func(action *Action, _ *Lifecycle) { action.Actor = "other" },
		"duplicate number": func(action *Action, _ *Lifecycle) {
			action.Operation = ActionPromiseAdd
		},
		"closed promise":       func(_ *Action, lifecycle *Lifecycle) { lifecycle.Promises[0].State = PromiseStateDone },
		"terminal instruction": func(_ *Action, lifecycle *Lifecycle) { lifecycle.State = StateDone },
	} {
		t.Run(name, func(t *testing.T) {
			lifecycle := base
			lifecycle.Promises = append([]Promise(nil), base.Promises...)
			action := promiseTestAction(ActionPromiseRedate, "lead", "instruction", lifecycle.CurrentID, 1)
			mutate(&action, &lifecycle)
			before := append([]Promise(nil), lifecycle.Promises...)
			// A stale, unauthorized, duplicate, or terminal change leaves the projected promise unchanged.
			if err := applyPromiseAction(&lifecycle, action); err == nil {
				t.Fatal("conflicting promise action succeeded")
			}
			if lifecycle.CurrentID != base.CurrentID || !reflect.DeepEqual(lifecycle.Promises, before) {
				t.Fatalf("conflict mutated lifecycle = %#v", lifecycle)
			}
		})
	}
}

func TestPromiseThirdRedateValidatesEscalation(t *testing.T) {
	root, input, _, promoted := promotedFixture(t, "lead", "lead")
	current := promoted.CurrentID
	var lastCreated time.Time
	for step, operation := range []string{ActionPromiseAdd, ActionPromiseRedate, ActionPromiseRedate} {
		action := promiseTestAction(operation, "lead", input.EventID, current, 1)
		action.Created = action.Created.Add(time.Duration(step) * time.Minute)
		action.Due = "2026-12-17T18:00:00Z"
		action.Reason = "deliver or move"
		_, lifecycle, _, err := Apply(root, action)
		if err != nil {
			t.Fatalf("setup %s: %v", operation, err)
		}
		current, lastCreated = lifecycle.CurrentID, action.Created
	}
	for index, tt := range []struct {
		name           string
		omitQuestion   bool
		mutateQuestion func(*format.Message)
		closeWith      string
	}{
		{name: "missing question", omitQuestion: true},
		{name: "wrong sender", mutateQuestion: func(message *format.Message) { message.Header.From = "other" }},
		{name: "wrong recipient", mutateQuestion: func(message *format.Message) { message.Header.To = []string{"other"} }},
		{name: "wrong task", mutateQuestion: func(message *format.Message) { message.Header.Context[format.TaskRefKey] = "other" }},
		{name: "wrong options", mutateQuestion: func(message *format.Message) {
			message.Header.Context[format.DecisionKey] = map[string]any{"options": []any{map[string]any{"label": "GO"}, map[string]any{"label": "LATER"}}}
		}},
		{name: "answered", closeWith: "answer"},
		{name: "settled", closeWith: "settled"},
		{name: "valid"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			suffix := string(rune('0' + index))
			question := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "zz-promise-question-" + suffix,
				From: "lead", To: []string{thread.HumanHandle}, Thread: "promise-escalation/" + suffix, Kind: format.KindQuestion,
				Created: lastCreated.Add(30 * time.Second).UTC().Format(time.RFC3339Nano),
				Context: map[string]any{format.TaskRefKey: input.EventID, format.DecisionKey: map[string]any{
					"options": []any{map[string]any{"label": "GO"}, map[string]any{"label": "NO GO"}},
				}}}, Body: "May I move the due time again?\n"}
			if tt.mutateQuestion != nil {
				tt.mutateQuestion(&question)
			}
			if !tt.omitQuestion {
				writePromiseThreadMessage(t, root, question)
			}
			if tt.closeWith != "" {
				closing := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "zz-promise-question-close-" + suffix,
					From: thread.HumanHandle, To: []string{"lead"}, Thread: question.Header.Thread, Kind: format.KindAnswer,
					Created: lastCreated.Add(time.Minute).UTC().Format(time.RFC3339Nano), Refs: []string{question.Header.ID}}}
				if tt.closeWith == "settled" {
					closing.Header.From, closing.Header.To = "lead", []string{thread.HumanHandle}
					closing.Header.Kind = format.KindDecision
					closing.Header.Labels = []string{thread.SettledThrough}
				}
				writePromiseThreadMessage(t, root, closing)
			}
			third := promiseTestAction(ActionPromiseRedate, "lead", input.EventID, current, 1)
			third.Created = lastCreated.Add(2 * time.Minute)
			third.Due = "2026-12-18T18:00:00Z"
			third.Reason = "the dependency moved again"
			third.EscalationID = question.Header.ID
			thirdID := derivedID(t, third)
			_, lifecycle, _, err := Apply(root, third)
			if tt.name != "valid" {
				if !errors.Is(err, ErrConflict) {
					t.Fatalf("invalid escalation = %v", err)
				}
				if tt.name == "wrong recipient" && !strings.Contains(err.Error(), "must be from the assignee to the owner") {
					t.Fatalf("wrong-recipient refusal = %v", err)
				}
				path := filepath.Join(root.Base(), "agents", "lead", "outbox", "sent", thirdID+".md")
				if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
					t.Fatalf("invalid escalation wrote %s: %v", path, statErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("valid escalation: %v", err)
			}
			if len(lifecycle.Promises) != 1 || len(lifecycle.Promises[0].History) != 3 || lifecycle.Promises[0].History[2].EscalationID != question.Header.ID {
				t.Fatalf("third re-date = %#v", lifecycle.Promises)
			}
		})
	}
}

func writePromiseThreadMessage(t *testing.T, root *fsq.DeliveryRoot, message format.Message) {
	t.Helper()
	data, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if err := root.EnsureAgentDirsSynced(message.Header.From); err != nil {
		t.Fatal(err)
	}
	outbox := fsq.MailboxRootRelativePath(message.Header.From, fsq.MailboxOutboxSent)
	if _, err := root.WriteFileAtomic(outbox, message.Header.ID+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, recipient := range message.Header.To {
		if _, err := fsq.DeliverToInbox(root, recipient, message.Header.ID+".md", data); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPromiseWritesRejectOutOfOrder(t *testing.T) {
	for _, tt := range []struct {
		name         string
		created      func(time.Time) time.Time
		smallerIDNow bool
	}{
		{name: "backdated", created: func(created time.Time) time.Time { return created.Add(-time.Second) }},
		{name: "same time smaller ID", created: func(created time.Time) time.Time { return created }, smallerIDNow: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root, input, _, promoted := promotedFixture(t, "lead", "lead")
			add := promiseTestAction(ActionPromiseAdd, "lead", input.EventID, promoted.CurrentID, 1)
			add.Due = "2026-12-16T18:00:00Z"
			add.Reason = "deliver"
			_, _, addID, err := Apply(root, add)
			if err != nil {
				t.Fatal(err)
			}
			add.MessageID = addID
			redate := promiseTestAction(ActionPromiseRedate, "lead", input.EventID, add.MessageID, 1)
			redate.Created = tt.created(add.Created)
			redate.Due = "2026-12-17T18:00:00Z"
			redate.Reason = "clock moved"
			// Agent IDs are derived, so pick the first reason whose ID at the
			// same stamp sorts before the add.
			for n := 0; tt.smallerIDNow && derivedID(t, redate) >= add.MessageID; n++ {
				redate.Reason = "clock moved " + string(rune('a'+n))
			}
			redate.MessageID = derivedID(t, redate)
			if _, _, _, err := Apply(root, redate); !errors.Is(err, ErrConflict) {
				t.Fatalf("out-of-order re-date = %v", err)
			}
			path := filepath.Join(root.Base(), "agents", "lead", "outbox", "sent", redate.MessageID+".md")
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("out-of-order re-date wrote %s: %v", path, err)
			}
			_, lifecycle, err := Project(root, root.Base(), input.EventID)
			if err != nil || lifecycle.CurrentID != add.MessageID {
				t.Fatalf("project after refusal = %#v, %v", lifecycle, err)
			}
		})
	}
}

func TestPromiseWrites(t *testing.T) {
	for _, operation := range []string{ActionPromiseAdd, ActionPromiseRedate, ActionPromiseClose} {
		t.Run(operation, func(t *testing.T) {
			root, input, _, promoted := promotedFixture(t, "lead", "lead")
			seed := promiseTestAction(ActionPromiseAdd, "lead", input.EventID, promoted.CurrentID, 1)
			seed.Due = "2026-12-16T18:00:00Z"
			seed.Reason = "deliver"
			seed.MessageID = derivedID(t, seed)
			writeActionHistory(t, root, seed)
			action := promiseTestAction(operation, "lead", input.EventID, seed.MessageID, 1)
			action.Created = action.Created.Add(time.Second)
			action.Reason = "valid text or reason"
			if operation == ActionPromiseAdd {
				action.Promise = 2
			}
			if operation != ActionPromiseClose {
				action.Due = "2026-12-17T18:00:00Z"
			}
			_, lifecycle, committed, err := Apply(root, action)
			if err != nil {
				t.Fatalf("released writer: %v", err)
			}
			action.MessageID = committed
			if lifecycle.CurrentID != action.MessageID {
				t.Fatalf("current lifecycle ID = %q, want %q", lifecycle.CurrentID, action.MessageID)
			}
			switch operation {
			case ActionPromiseAdd:
				if len(lifecycle.Promises) != 2 || lifecycle.Promises[1].Text != action.Reason {
					t.Fatalf("added promise = %#v", lifecycle.Promises)
				}
			case ActionPromiseRedate:
				if len(lifecycle.Promises) != 1 || lifecycle.Promises[0].Due != action.Due || len(lifecycle.Promises[0].History) != 1 {
					t.Fatalf("re-dated promise = %#v", lifecycle.Promises)
				}
			case ActionPromiseClose:
				if len(lifecycle.Promises) != 1 || lifecycle.Promises[0].State != PromiseStateDone {
					t.Fatalf("closed promise = %#v", lifecycle.Promises)
				}
			}
			for _, path := range []string{
				filepath.Join("agents", "lead", "outbox", "sent", action.MessageID+".md"),
				filepath.Join("agents", "user", "inbox", "new", action.MessageID+".md"),
			} {
				if _, err := os.Stat(filepath.Join(root.Base(), path)); err != nil {
					t.Fatalf("released write did not create %s: %v", path, err)
				}
			}
		})
	}
}
