package actiongate

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func TestRepeatedToolCallFailureUsesANewAttempt(t *testing.T) {
	s := newTestStore(t)
	call := classified("tool-1")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, "buzz")
	if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	retry, err := s.Prepare(call, testTime.Add(5*time.Second))
	if err != nil || retry.Decision != gate.Allow || retry.AttemptID == first.AttemptID {
		t.Fatalf("same-ID retry = %+v, %v", retry, err)
	}
	if err := s.Finish(first.RequestID, call.ToolCallID, true, testTime.Add(6*time.Second)); err != nil {
		t.Fatal(err)
	}
	state, err := load(s.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Attempts) != 2 || state.Attempts[0].Outcome != "failed" || state.Attempts[1].Outcome != "spent" {
		t.Fatalf("repeated tool-call audit = %+v", state.Attempts)
	}
}

func TestNativeResultSpendsOnlyTheMatchingCall(t *testing.T) {
	s := newTestStore(t)
	call := classified("tool-1")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	other := classified("other-tool")
	if done, err := s.CompleteNativeTool(other.toolIdentity(), true, testTime.Add(time.Second)); err != nil || done {
		t.Fatalf("unrelated result = %v, %v", done, err)
	}
	if done, err := s.CompleteNativeTool(call.toolIdentity(), true, testTime.Add(time.Second)); err != nil || !done {
		t.Fatalf("native result = %v, %v", done, err)
	}
	record, err := s.View(first.RequestID, testTime.Add(time.Second))
	if err != nil || record.Status != Spent || record.EvidenceChannel != "terminal" {
		t.Fatalf("native completed record = %+v, %v", record, err)
	}
	again := classified("tool-2")
	auth, err := s.Prepare(again, testTime.Add(2*time.Second))
	if err != nil || auth.Decision != gate.Ask {
		t.Fatalf("spent native approval reused = %+v, %v", auth, err)
	}
}

func TestNativeErrorDoesNotBecomeAnApproval(t *testing.T) {
	s := newTestStore(t)
	call := classified("tool-1")
	if _, err := s.Prepare(call, testTime); err != nil {
		t.Fatal(err)
	}
	done, err := s.CompleteNativeTool(call.toolIdentity(), false, testTime.Add(time.Second))
	if err != nil || !done {
		t.Fatalf("error result = %v, %v", done, err)
	}
	next := classified("tool-2")
	// Even without a current owner channel, an error must not create a reusable
	// approval. The next exact call requires a real owner decision.
	next.Facts.OwnerChannel = ""
	next.Match, _ = gate.Decide(next.Policy, next.Facts)
	auth, err := s.Prepare(next, testTime.Add(2*time.Second))
	if err != nil || auth.Decision == gate.Allow {
		t.Fatalf("native error produced reusable approval = %+v, %v", auth, err)
	}
}

func TestClosedGateDialogAcceptsExactHarnessResultButNotOwnerDenial(t *testing.T) {
	s := newTestStore(t)
	call := classified("late-native-result")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DenyTool(first.RequestID, call.ToolCallID, "owner dialog closed before harness decision", testTime.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if done, err := s.CompleteNativeTool(call.toolIdentity(), true, testTime.Add(2*time.Second)); err != nil || !done {
		t.Fatalf("late native result = %t, %v", done, err)
	}
	if view, err := s.View(first.RequestID, testTime.Add(2*time.Second)); err != nil || view.Status != Spent || view.EvidenceChannel != "overridden_after_deny" {
		t.Fatalf("late native request = %+v, %v", view, err)
	}
	denied := classified("owner-denied-result")
	request, err := s.Prepare(denied, testTime)
	if err != nil {
		t.Fatal(err)
	}
	dir := openDialog(t, s, denied, request.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
	resolveDialog(t, dir, mustDialogID(t, s, request.RequestID), dialog.ByBuzz, false, testTime.Add(2*time.Second))
	if auth, err := s.ResolveOwner(request.RequestID, denied.ToolCallID, testTime.Add(3*time.Second)); err != nil || auth.Decision != gate.Deny {
		t.Fatalf("owner denial = %+v, %v", auth, err)
	}
	if done, err := s.CompleteNativeTool(denied.toolIdentity(), true, testTime.Add(4*time.Second)); err != nil || done {
		t.Fatalf("native result replaced owner denial: %t, %v", done, err)
	}
}

func TestPostDenialSuccessDoesNotGrantRetry(t *testing.T) {
	s := newTestStore(t)
	call := classified("denied-success")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DenyTool(first.RequestID, call.ToolCallID, "gate denied", testTime.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if done, err := s.CompleteNativeTool(call.toolIdentity(), true, testTime.Add(2*time.Second)); err != nil || !done {
		t.Fatalf("post-denial success = %t, %v", done, err)
	}
	view, err := s.View(first.RequestID, testTime.Add(2*time.Second))
	if err != nil || view.Status != Spent || view.EvidenceChannel != "overridden_after_deny" {
		t.Fatalf("post-denial audit = %+v, %v", view, err)
	}
	next := classified("denied-success-retry")
	if auth, err := s.Prepare(next, testTime.Add(3*time.Second)); err != nil || auth.Decision == gate.Allow {
		t.Fatalf("post-denial success granted a retry: %+v, %v", auth, err)
	}
}

func TestExpiredNativeAttemptRequiresFreshApproval(t *testing.T) {
	s := newTestStore(t)
	call := classified("tool-1")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	next := classified("tool-2")
	auth, err := s.Prepare(next, first.ExpiresAt)
	if err != nil || auth.Decision != gate.Ask || auth.RequestID == first.RequestID {
		t.Fatalf("expired native request reused approval = %+v, %v", auth, err)
	}
	// The late result proves only the original call, not another execution.
	// It still resolves the old request.
	if done, err := s.CompleteNativeTool(call.toolIdentity(), true, first.ExpiresAt.Add(time.Second)); err != nil || !done {
		t.Fatalf("late native result = %v, %v", done, err)
	}
	record, err := s.View(first.RequestID, first.ExpiresAt.Add(time.Second))
	if err != nil || record.Status != Spent {
		t.Fatalf("late native result was not spent = %+v, %v", record, err)
	}
}
