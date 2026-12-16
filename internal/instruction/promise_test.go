package instruction

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func promiseTestAction(operation, actor, instructionID, expected string, number int) Action {
	action := newTestAction(operation, actor, instructionID)
	action.MessageID = "zz-" + operation + "-" + instructionID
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

func TestPromiseWritesClosed(t *testing.T) {
	for _, operation := range []string{ActionPromiseAdd, ActionPromiseRedate, ActionPromiseClose} {
		t.Run(operation, func(t *testing.T) {
			root, input, _, promoted := promotedFixture(t, "lead", "lead")
			seed := promiseTestAction(ActionPromiseAdd, "lead", input.EventID, promoted.CurrentID, 1)
			seed.Due = "2026-12-16T18:00:00Z"
			seed.Reason = "deliver"
			writeActionHistory(t, root, seed)
			action := promiseTestAction(operation, "lead", input.EventID, seed.MessageID, 1)
			action.MessageID = "zz-" + operation + "-gated"
			action.Reason = "valid text or reason"
			if operation == ActionPromiseAdd {
				action.Promise = 2
			}
			if operation != ActionPromiseClose {
				action.Due = "2026-12-17T18:00:00Z"
			}
			// The reader release refuses every writer before creating a lifecycle entry.
			if _, _, err := Apply(root, action); !errors.Is(err, ErrPromiseWritesUnavailable) {
				t.Fatalf("closed writer = %v", err)
			}
			for _, path := range []string{
				filepath.Join("agents", "lead", "outbox", "sent", action.MessageID+".md"),
				filepath.Join("agents", "user", "inbox", "new", action.MessageID+".md"),
			} {
				if _, err := os.Stat(filepath.Join(root.Base(), path)); !os.IsNotExist(err) {
					t.Fatalf("gated write created %s: %v", path, err)
				}
			}
		})
	}
}
