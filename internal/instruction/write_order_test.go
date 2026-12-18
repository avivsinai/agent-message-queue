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

// Regression for the #2649 defect hunt: a committed sender copy without
// owner delivery must converge on retry, not leave a hidden promotion.
func TestUndeliveredLifecycleActionConvergesOnRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory mode refusal requires Unix permissions")
	}
	fixture, input := newLifecycleRecord(t, "complete the exact owner instruction\n")
	root := fixture.root
	if err := root.EnsureAgentDirs(thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	promotion := newTestAction(ActionPromote, "lead", input.EventID)
	promotion.Kind = TypeInstruction
	promotion.Assignee = "lead"
	promotion = withDerivedID(t, promotion)
	inboxNew := filepath.Join(root.Base(), "agents", thread.HumanHandle, "inbox", "new")
	if err := os.Chmod(inboxNew, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(inboxNew, 0o700) })
	_, lifecycle, _, err := Apply(root, promotion)
	if err == nil || lifecycle.State != "" || !strings.Contains(err.Error(), promotion.MessageID) {
		t.Fatalf("undelivered promotion = %#v, %v", lifecycle, err)
	}
	_, projected, err := Project(root, root.Base(), input.EventID)
	if err != nil || projected.State != StateUnpromoted {
		t.Fatalf("undelivered projection = %#v, %v", projected, err)
	}
	if err := os.Chmod(inboxNew, 0o700); err != nil {
		t.Fatal(err)
	}
	waiting := promotion.MessageID
	promotion.MessageID = "retry-with-a-new-id"
	promotion.Created = promotion.Created.Add(time.Second)
	_, lifecycle, _, err = Apply(root, promotion)
	if err != nil || lifecycle.State != StateOpen || lifecycle.CurrentID != waiting {
		t.Fatalf("retry = %#v, %v", lifecycle, err)
	}
	_, projected, err = Project(root, root.Base(), input.EventID)
	if err != nil || projected.State != StateOpen {
		t.Fatalf("retried projection = %#v, %v", projected, err)
	}
	entries, err := root.ReadDir("agents/lead/outbox/sent")
	if err != nil {
		t.Fatal(err)
	}
	promotions := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "lifecycle-") || strings.HasPrefix(entry.Name(), "retry-") {
			promotions++
		}
	}
	if promotions != 1 {
		t.Fatalf("sender promotions = %d, want 1", promotions)
	}
}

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

// withDerivedID gives an agent action the ID the CLI writes it under.
func withDerivedID(t *testing.T, action Action) Action {
	t.Helper()
	id, err := DerivedActionID(action)
	if err != nil {
		t.Fatal(err)
	}
	action.MessageID = id
	return action
}

// Review finding (#2689 round 2): a promise due with a UTC offset is stored
// normalized, so an exact retry must compare normalized content.
func TestUndeliveredPromiseWithOffsetDueDeliversOnRetry(t *testing.T) {
	root, input, _, promoted := promotedFixture(t, "lead", "lead")
	restore := refuseOwnerDelivery(t, root)
	add := promiseTestAction(ActionPromiseAdd, "lead", input.EventID, promoted.CurrentID, 1)
	add.Due = "2026-12-16T20:00:00+02:00"
	add.Reason = "deliver the exact result"
	add = withDerivedID(t, add)
	if _, _, _, err := Apply(root, add); err == nil {
		t.Fatal("refused owner delivery succeeded")
	}
	restore()
	retry := add
	retry.MessageID, retry.Created = "zz-retry-offset-due", add.Created.Add(time.Second)
	_, lifecycle, _, err := Apply(root, retry)
	if err != nil || lifecycle.CurrentID != add.MessageID || len(lifecycle.Promises) != 1 || lifecycle.Promises[0].Due != "2026-12-16T18:00:00Z" {
		t.Fatalf("retry = %#v, %v", lifecycle, err)
	}
	if !ownerInboxHas(t, root, add.MessageID) {
		t.Fatal("retry did not deliver the waiting copy")
	}
}

// Review finding (#2689 round 2): a waiting copy whose header ID differs from
// its filename is refused, as the owner history reader refuses it.
func TestUndeliveredCopyWithAnotherHeaderIDRefuses(t *testing.T) {
	root, input, _, promoted := promotedFixture(t, "lead", "lead")
	done := newTestAction(ActionResolve, "lead", input.EventID)
	done.ExpectedID, done.State = promoted.CurrentID, StateDone
	derived := withDerivedID(t, done).MessageID
	message, err := actionMessage(done)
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
	retry := done
	retry.MessageID, retry.Created = "zz-retry-done", done.Created.Add(time.Second)
	if _, _, _, err := Apply(root, retry); !errors.Is(err, ErrConflict) {
		t.Fatalf("mismatched waiting copy = %v", err)
	}
	for _, id := range []string{done.MessageID, derived, retry.MessageID} {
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
		action.MessageID = "zz-promise-step-" + string(rune('0'+step))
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
	third.MessageID = "zz-promise-third"
	third.Created = lastCreated.Add(2 * time.Minute)
	third.Due = "2026-12-18T18:00:00Z"
	third.Reason = "the dependency moved again"
	third.EscalationID = question.Header.ID
	third = withDerivedID(t, third)
	if _, _, _, err := Apply(root, third); err == nil {
		t.Fatal("refused owner delivery succeeded")
	}
	writePromiseThreadMessage(t, root, format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "zz-promise-no-go",
		From: thread.HumanHandle, To: []string{"lead"}, Thread: question.Header.Thread, Kind: format.KindAnswer,
		Created: lastCreated.Add(time.Minute).UTC().Format(time.RFC3339Nano), Refs: []string{question.Header.ID}}, Body: "NO GO\n"})
	restore()
	retry := third
	retry.MessageID, retry.Created = "zz-promise-third-retry", third.Created.Add(time.Second)
	if _, _, _, err := Apply(root, retry); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "question is answered or settled") {
		t.Fatalf("retry after NO GO = %v", err)
	}
	if ownerInboxHas(t, root, third.MessageID) || ownerInboxHas(t, root, retry.MessageID) {
		t.Fatal("retry after NO GO delivered the re-date")
	}
}

// Review finding (#2689 round 2): reusing a waiting copy's ID for another
// action refuses and leaves the waiting copy unchanged.
func TestReusedIDKeepsUndeliveredCopy(t *testing.T) {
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
	path := filepath.Join(root.Base(), "agents", "lead", "outbox", "sent", first.MessageID+".md")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	reuse := newTestAction(ActionPromote, "lead", other.EventID)
	reuse.Kind, reuse.Assignee, reuse.MessageID = TypeInstruction, "lead", first.MessageID
	if _, _, _, err := Apply(root, reuse); !errors.Is(err, ErrConflict) {
		t.Fatalf("reused ID = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("reused ID changed the waiting copy: %v", err)
	}
}

// Review finding (#2689 round 3): the retry lookup reads only the action's
// own names, so an unreadable ordinary sent file blocks no lifecycle action.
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
	add = withDerivedID(t, add)
	if _, lifecycle, _, err := Apply(root, add); err != nil || lifecycle.CurrentID != add.MessageID {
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
		{name: "same time smaller ID", created: func(created time.Time) time.Time { return created }, messageID: "aa-owner-done"},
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
