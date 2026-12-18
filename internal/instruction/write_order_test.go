package instruction

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// refuseOwnerDelivery makes owner-inbox delivery fail until restore runs.
func refuseOwnerDelivery(t *testing.T, root *fsq.DeliveryRoot) (restore func()) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("directory mode refusal requires Unix permissions")
	}
	if err := root.EnsureAgentDirs(thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	inboxNew := filepath.Join(root.Base(), "agents", thread.HumanHandle, "inbox", "new")
	if err := os.Chmod(inboxNew, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(inboxNew, 0o700) })
	return func() {
		if err := os.Chmod(inboxNew, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func ownerInboxHas(t *testing.T, root *fsq.DeliveryRoot, id string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(root.Base(), "agents", thread.HumanHandle, "inbox", "new", id+".md"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

// derivedID is the ID Apply gives an agent action on its first attempt.
func derivedID(t *testing.T, action Action) string {
	t.Helper()
	suffix, err := lifecycleSuffix(action)
	if err != nil {
		t.Fatal(err)
	}
	return action.Created.UTC().Format(fsq.IDStampLayout) + suffix
}

// Regression for the #2649 defect hunt: a committed sender copy without
// owner delivery must converge on retry, not leave a hidden promotion.
func TestUndeliveredLifecycleActionConvergesOnRetry(t *testing.T) {
	fixture, input := newLifecycleRecord(t, "complete the exact owner instruction\n")
	root := fixture.root
	promotion := newTestAction(ActionPromote, "lead", input.EventID)
	promotion.Kind, promotion.Assignee = TypeInstruction, "lead"
	waiting := derivedID(t, promotion)
	restore := refuseOwnerDelivery(t, root)
	_, lifecycle, _, err := Apply(root, promotion)
	if err == nil || lifecycle.State != "" || !strings.Contains(err.Error(), waiting) {
		t.Fatalf("undelivered promotion = %#v, %v", lifecycle, err)
	}
	_, projected, err := Project(root, root.Base(), input.EventID)
	if err != nil || projected.State != StateUnpromoted {
		t.Fatalf("undelivered projection = %#v, %v", projected, err)
	}
	restore()
	promotion.Created = promotion.Created.Add(time.Second)
	_, lifecycle, committed, err := Apply(root, promotion)
	if err != nil || committed != waiting || lifecycle.State != StateOpen || lifecycle.CurrentID != waiting {
		t.Fatalf("retry = %q, %#v, %v", committed, lifecycle, err)
	}
	_, projected, err = Project(root, root.Base(), input.EventID)
	if err != nil || projected.State != StateOpen {
		t.Fatalf("retried projection = %#v, %v", projected, err)
	}
	entries, err := root.ReadDir("agents/lead/outbox/sent")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != waiting+".md" {
		t.Fatalf("sender copies = %v, want one %s.md", entries, waiting)
	}
}

// Review finding (#2689 round 2): a promise due with a UTC offset is stored
// normalized, so an exact retry must compare normalized content.
func TestUndeliveredPromiseWithOffsetDueDeliversOnRetry(t *testing.T) {
	root, input, _, promoted := promotedFixture(t, "lead", "lead")
	restore := refuseOwnerDelivery(t, root)
	add := promiseTestAction(ActionPromiseAdd, "lead", input.EventID, promoted.CurrentID, 1)
	add.Due = "2026-12-16T20:00:00+02:00"
	add.Reason = "deliver the exact result"
	if _, _, _, err := Apply(root, add); err == nil {
		t.Fatal("refused owner delivery succeeded")
	}
	restore()
	waiting := derivedID(t, add)
	add.Created = add.Created.Add(time.Second)
	_, lifecycle, _, err := Apply(root, add)
	if err != nil || lifecycle.CurrentID != waiting || len(lifecycle.Promises) != 1 || lifecycle.Promises[0].Due != "2026-12-16T18:00:00Z" {
		t.Fatalf("retry = %#v, %v", lifecycle, err)
	}
	if !ownerInboxHas(t, root, waiting) {
		t.Fatal("retry did not deliver the waiting copy")
	}
}

// Review finding (#2689 round 2): a waiting copy whose header ID differs from
// its filename is refused, as the owner history reader refuses it.
func TestUndeliveredCopyWithAnotherHeaderIDRefuses(t *testing.T) {
	root, input, _, promoted := promotedFixture(t, "lead", "lead")
	done := newTestAction(ActionResolve, "lead", input.EventID)
	done.ExpectedID, done.State = promoted.CurrentID, StateDone
	derived := derivedID(t, done)
	renamed := done
	renamed.MessageID = "renamed-copy"
	message, err := actionMessage(renamed)
	if err != nil {
		t.Fatal(err)
	}
	data, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Join("agents", "lead", "outbox", "sent"), derived+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := Apply(root, done); !errors.Is(err, ErrConflict) {
		t.Fatalf("mismatched waiting copy = %v", err)
	}
	for _, id := range []string{derived, renamed.MessageID} {
		if ownerInboxHas(t, root, id) {
			t.Fatalf("mismatched waiting copy delivered %s", id)
		}
	}
}

// Review finding (#2689 round 2): a waiting re-date passes the escalation
// checks again before delivery, so an owner NO GO in between refuses it.
func TestUndeliveredRedateRechecksEscalation(t *testing.T) {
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
	question := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "zz-promise-question",
		From: "lead", To: []string{thread.HumanHandle}, Thread: "promise-escalation/retry", Kind: format.KindQuestion,
		Created: lastCreated.Add(30 * time.Second).UTC().Format(time.RFC3339Nano),
		Context: map[string]any{format.TaskRefKey: input.EventID, format.DecisionKey: map[string]any{
			"options": []any{map[string]any{"label": "GO"}, map[string]any{"label": "NO GO"}},
		}}}, Body: "May I move the due time again?\n"}
	writePromiseThreadMessage(t, root, question)
	restore := refuseOwnerDelivery(t, root)
	third := promiseTestAction(ActionPromiseRedate, "lead", input.EventID, current, 1)
	third.Created = lastCreated.Add(2 * time.Minute)
	third.Due = "2026-12-18T18:00:00Z"
	third.Reason = "the dependency moved again"
	third.EscalationID = question.Header.ID
	waiting := derivedID(t, third)
	if _, _, _, err := Apply(root, third); err == nil {
		t.Fatal("refused owner delivery succeeded")
	}
	writePromiseThreadMessage(t, root, format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "zz-promise-no-go",
		From: thread.HumanHandle, To: []string{"lead"}, Thread: question.Header.Thread, Kind: format.KindAnswer,
		Created: lastCreated.Add(time.Minute).UTC().Format(time.RFC3339Nano), Refs: []string{question.Header.ID}}, Body: "NO GO\n"})
	restore()
	third.Created = third.Created.Add(time.Second)
	if _, _, _, err := Apply(root, third); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "question is answered or settled") {
		t.Fatalf("retry after NO GO = %v", err)
	}
	if ownerInboxHas(t, root, waiting) {
		t.Fatal("retry after NO GO delivered the re-date")
	}
}

// Review finding (#2689 round 2): an agent action cannot take another
// action's ID, so a waiting copy is never overwritten.
func TestAgentActionRefusesAnotherID(t *testing.T) {
	fixture, input := newLifecycleRecord(t, "complete the exact owner instruction\n")
	root := fixture.root
	other := addLifecycleRecord(t, fixture, "captured-other", "another owner instruction\n", input.ObservedAt.Add(time.Minute))
	restore := refuseOwnerDelivery(t, root)
	first := newTestAction(ActionPromote, "lead", input.EventID)
	first.Kind, first.Assignee = TypeInstruction, "lead"
	if _, _, _, err := Apply(root, first); err == nil {
		t.Fatal("refused owner delivery succeeded")
	}
	restore()
	waiting := derivedID(t, first)
	path := filepath.Join(root.Base(), "agents", "lead", "outbox", "sent", waiting+".md")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	reuse := newTestAction(ActionPromote, "lead", other.EventID)
	reuse.Kind, reuse.Assignee, reuse.MessageID = TypeInstruction, "lead", waiting
	if _, _, _, err := Apply(root, reuse); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("reused ID = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("reused ID changed the waiting copy: %v", err)
	}
}

// Review ruling (#2689 round 4): a different action at the same expected ID
// commits on its own; the waiting copy it makes stale is never delivered.
func TestStaleWaitingCopyIsNotDelivered(t *testing.T) {
	root, input, _, promoted := promotedFixture(t, "lead", "lead")
	restore := refuseOwnerDelivery(t, root)
	first := promiseTestAction(ActionPromiseAdd, "lead", input.EventID, promoted.CurrentID, 1)
	first.Due, first.Reason = "2026-12-16T18:00:00Z", "first promise text"
	stale := derivedID(t, first)
	if _, _, _, err := Apply(root, first); err == nil {
		t.Fatal("refused owner delivery succeeded")
	}
	restore()
	second := first
	second.Reason = "second promise text"
	if _, _, _, err := Apply(root, second); err != nil {
		t.Fatalf("different action at the same expected ID: %v", err)
	}
	first.Created = first.Created.Add(time.Second)
	if _, _, _, err := Apply(root, first); !errors.Is(err, ErrConflict) {
		t.Fatalf("retry of the stale copy = %v", err)
	}
	if ownerInboxHas(t, root, stale) {
		t.Fatal("stale waiting copy was delivered")
	}
}

// Review ruling (#2689 round 4): two sender copies of one action under
// different stamps refuse; neither is chosen or delivered.
func TestTwoCopiesOfOneActionRefuse(t *testing.T) {
	root, input, _, promoted := promotedFixture(t, "lead", "lead")
	done := newTestAction(ActionResolve, "lead", input.EventID)
	done.ExpectedID, done.State = promoted.CurrentID, StateDone
	var names []string
	for _, offset := range []time.Duration{0, time.Second} {
		copyAction := done
		copyAction.Created = done.Created.Add(offset)
		copyAction.MessageID = derivedID(t, copyAction)
		message, err := actionMessage(copyAction)
		if err != nil {
			t.Fatal(err)
		}
		data, err := message.MarshalPreserveBody()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := root.WriteFileAtomic(filepath.Join("agents", "lead", "outbox", "sent"), copyAction.MessageID+".md", data, 0o600); err != nil {
			t.Fatal(err)
		}
		names = append(names, copyAction.MessageID)
	}
	done.Created = done.Created.Add(time.Minute)
	if _, _, _, err := Apply(root, done); !errors.Is(err, ErrConflict) {
		t.Fatalf("two waiting copies = %v", err)
	}
	for _, id := range names {
		if ownerInboxHas(t, root, id) {
			t.Fatalf("one of two waiting copies was delivered: %s", id)
		}
	}
}

// Review ruling (#2689 round 4): a replay under the same ID with a new
// creation time returns the committed action, but a changed body refuses.
func TestReplayToleratesCreatedButNotBody(t *testing.T) {
	root, input, _, promoted := promotedFixture(t, "lead", "lead")
	deviate := newTestAction(ActionResolve, thread.HumanHandle, input.EventID)
	deviate.ExpectedID, deviate.State, deviate.Reason = promoted.CurrentID, StateDeviated, "the owner changed course\n"
	if _, _, _, err := Apply(root, deviate); err != nil {
		t.Fatal(err)
	}
	deviate.Created = deviate.Created.Add(time.Second)
	if _, lifecycle, committed, err := Apply(root, deviate); err != nil || committed != deviate.MessageID || lifecycle.CurrentID != deviate.MessageID {
		t.Fatalf("replay with a new creation time = %q, %#v, %v", committed, lifecycle, err)
	}
	deviate.Reason = "a different reason\n"
	if _, _, _, err := Apply(root, deviate); !errors.Is(err, ErrConflict) {
		t.Fatalf("replay with a changed body = %v", err)
	}
}

// Review finding (#2689 round 3): the retry lookup reads only the action's
// own name, so an unreadable ordinary sent file blocks no lifecycle action.
func TestLifecycleActionIgnoresOtherSentFiles(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file mode refusal requires a non-root Unix user")
	}
	root, input, _, promoted := promotedFixture(t, "lead", "lead")
	other := filepath.Join(root.Base(), "agents", "lead", "outbox", "sent", "ordinary-status.md")
	if err := os.WriteFile(other, []byte("unreadable ordinary message\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	add := promiseTestAction(ActionPromiseAdd, "lead", input.EventID, promoted.CurrentID, 1)
	add.Due, add.Reason = "2026-12-16T18:00:00Z", "deliver the exact result"
	if _, lifecycle, committed, err := Apply(root, add); err != nil || lifecycle.CurrentID != committed {
		t.Fatalf("action beside an unreadable sent file = %#v, %v", lifecycle, err)
	}
}

func TestOwnerDoneRejectOutOfOrder(t *testing.T) {
	for _, tt := range []struct {
		name      string
		created   func(time.Time) time.Time
		messageID string
	}{
		{name: "backdated", created: func(created time.Time) time.Time { return created.Add(-time.Second) }, messageID: "zz-owner-done"},
		{name: "same time smaller ID", created: func(created time.Time) time.Time { return created }, messageID: "0-owner-done"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root, input, promotion, promoted := promotedFixture(t, "lead", "lead")
			resolve := newTestAction(ActionResolve, "user", input.EventID)
			resolve.MessageID = tt.messageID
			resolve.Created = tt.created(promotion.Created)
			resolve.ExpectedID = promoted.CurrentID
			resolve.State = StateDone
			if _, _, _, err := Apply(root, resolve); !errors.Is(err, ErrConflict) {
				t.Fatalf("out-of-order owner Done = %v", err)
			}
			path := filepath.Join(root.Base(), "agents", "user", "outbox", "sent", resolve.MessageID+".md")
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("out-of-order owner Done wrote %s: %v", path, err)
			}
			_, lifecycle, err := Project(root, root.Base(), input.EventID)
			if err != nil || lifecycle.CurrentID != promoted.CurrentID {
				t.Fatalf("project after refusal = %#v, %v", lifecycle, err)
			}
		})
	}
}
