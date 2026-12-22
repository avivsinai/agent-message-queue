package actiongate

import (
	"errors"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzevent"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func pendingExternalBoardRequest(t *testing.T) (*Store, Call, string, string) {
	t.Helper()
	store := newTestStore(t)
	call := externalExpiryCall("tool-1")
	verifier := func(Request, dialog.Request, buzzevent.Event, time.Time, time.Time) error {
		t.Fatal("the first external request must not invoke approval verification")
		return nil
	}
	auth, err := store.PrepareExternal(call, testTime, verifier)
	if err != nil || auth.Decision != gate.Ask {
		t.Fatalf("prepare external = %+v, %v", auth, err)
	}
	dir := boardDialog(t, store, call, auth.RequestID, false)
	if err := binding.WriteNamed(binding.Binding{Name: "test-binding", Carrier: binding.CarrierNative, Harness: call.Facts.Harness,
		Root: t.TempDir(), Target: "fixture-target", NativeSession: call.Facts.Session, BoundAt: testTime.Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	return store, call, auth.RequestID, dir
}

func TestBoardOwnerExternalDenialIsConsumedByExactRetry(t *testing.T) {
	store, call, id, dir := pendingExternalBoardRequest(t)
	auth, err := store.RecordBoardDenial(id, call.ToolCallID, "board-external-denial", boardToolDigest(t, store, id, testTime), testTime.Add(2*time.Second))
	if err != nil || auth.Decision != gate.Deny || auth.RequestID != id {
		t.Fatalf("external board denial = %+v, %v", auth, err)
	}
	view, err := store.View(id, testTime.Add(2*time.Second))
	if err != nil || view.Status != Pending || view.DecidedAt != nil || view.EvidenceChannel != "" {
		t.Fatalf("board denial bypassed external retry reconciliation: %+v, %v", view, err)
	}
	auth, err = store.RecordBoardDenial(id, call.ToolCallID, "board-external-denial-other", boardToolDigest(t, store, id, testTime), testTime.Add(2*time.Second))
	if !errors.Is(err, ErrBoardDecisionConflict) || !errors.Is(err, ErrBoardDenialConflict) || auth.Decision != gate.Deny {
		t.Fatalf("different external denial was not a typed denial conflict: %+v, %v", auth, err)
	}
	_, _, answer, resolved, err := dialog.Lookup(dir, view.DialogID)
	if err != nil || answer == nil || answer.By != dialog.ByBoard || resolved == nil || resolved.Outcome != dialog.OutcomeDenied {
		t.Fatalf("external once denial was not recorded: answer=%+v resolved=%+v err=%v", answer, resolved, err)
	}
	retry := call
	retry.ToolCallID = "tool-2"
	verifier := func(Request, dialog.Request, buzzevent.Event, time.Time, time.Time) error {
		t.Fatal("external denial must not invoke signed approval verification")
		return nil
	}
	auth, err = store.PrepareExternal(retry, testTime.Add(3*time.Second), verifier)
	if err != nil || auth.Decision != gate.Deny || auth.RequestID != id {
		t.Fatalf("exact retry after board denial = %+v, %v", auth, err)
	}
	view, err = store.View(id, testTime.Add(3*time.Second))
	if err != nil || view.Status != Denied || view.ActiveAttempt != "" {
		t.Fatalf("exact retry did not record external denial: %+v, %v", view, err)
	}
	rootBefore, dialogBefore := actionGateTreeDigest(t, store.root.Base()), actionGateTreeDigest(t, dir)
	auth, err = store.RecordBoardDenial(id, call.ToolCallID, "board-external-denial", boardToolDigest(t, store, id, testTime), testTime.Add(4*time.Second))
	if err != nil || auth.Decision != gate.Deny {
		t.Fatalf("consumed exact board replay = %+v, %v", auth, err)
	}
	if rootAfter, dialogAfter := actionGateTreeDigest(t, store.root.Base()), actionGateTreeDigest(t, dir); rootAfter != rootBefore || dialogAfter != dialogBefore {
		t.Fatal("consumed exact replay changed the approval or dialog tree")
	}
	_, err = store.RecordBoardDenial(id, call.ToolCallID, "board-external-denial-third", boardToolDigest(t, store, id, testTime), testTime.Add(5*time.Second))
	if !errors.Is(err, ErrBoardDenialConflict) {
		t.Fatalf("consumed external denial lost its typed conflict: %v", err)
	}
}
