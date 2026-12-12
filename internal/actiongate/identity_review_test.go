package actiongate

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func TestPendingDialogRequiresOneMatchingReservation(t *testing.T) {
	s := newTestStore(t)
	call := classified("dialog-tool-1")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	identity := call.toolIdentity()
	identity.ToolCallID = ""
	request, found, err := s.PendingDialog(identity, testTime)
	if err != nil || !found || request.ID != first.RequestID || request.ToolCallID != call.ToolCallID {
		t.Fatalf("dialog reservation = %+v, %t, %v", request, found, err)
	}
	wrong := call.toolIdentity()
	wrong.ToolCallID = "another-call"
	if _, found, _ := s.PendingDialog(wrong, testTime); found {
		t.Fatal("different tool-call identity matched the reservation")
	}
	other := classified("dialog-tool-2")
	other.Facts.Cwd = "/tmp/approval-fixture-other"
	other.Facts.Repository.Worktree = other.Facts.Cwd
	other.Match, _ = gate.Decide(other.Policy, other.Facts)
	if _, err := s.Prepare(other, testTime); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.PendingDialog(identity, testTime); err == nil || found {
		t.Fatalf("ambiguous dialog = %t, %v", found, err)
	}
	identity.Input = json.RawMessage(`{"command":"gh pr approve 42"}`)
	if _, found, err := s.PendingDialog(identity, testTime); err != nil || found {
		t.Fatalf("different tool digest matched: %t, %v", found, err)
	}
}

func TestDialogBindingRejectsChangedToolInput(t *testing.T) {
	s := newTestStore(t)
	call := classified("digest-tool")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
	view, err := s.View(first.RequestID, testTime.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	_, req, _, _, err := dialog.Lookup(dir, view.DialogID)
	if err != nil {
		t.Fatal(err)
	}
	mismatch := json.RawMessage(`{"command":"gh pr approve 42"}`)
	if err := s.BindDialog(view.ID, call.ToolCallID, "test-binding", req, mismatch, testTime.Add(time.Second)); err == nil || !strings.Contains(err.Error(), "tool input differs") {
		t.Fatalf("changed tool input binding = %v", err)
	}
}

func TestActiveCompletionRequiresExactToolCallID(t *testing.T) {
	for _, test := range []struct {
		name      string
		succeeded bool
	}{
		{name: "failure"},
		{name: "success", succeeded: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("active-call")
			first, err := s.Prepare(call, testTime)
			if err != nil {
				t.Fatal(err)
			}
			active := approve(t, s, call, first.RequestID, dialog.ByBuzz)
			other := call
			other.ToolCallID = "different-call"
			done, err := s.FinishTool(other.toolIdentity(), test.succeeded, testTime.Add(5*time.Second))
			if err != nil || done {
				t.Fatalf("other tool completion = %t, %v", done, err)
			}
			view, err := s.View(first.RequestID, testTime.Add(5*time.Second))
			if err != nil || view.Status != Approved || view.ActiveAttempt != active.AttemptID {
				t.Fatalf("other tool completed active reservation: %+v, %v", view, err)
			}
		})
	}
}

func TestDialogBindingRejectsDifferentSessionOrTool(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*dialog.Request)
	}{
		{name: "session", mutate: func(r *dialog.Request) { r.Session = "different-session" }},
		{name: "tool", mutate: func(r *dialog.Request) { r.Tool = "OtherTool" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("identity-tool")
			first, err := s.Prepare(call, testTime)
			if err != nil {
				t.Fatal(err)
			}
			dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
			view, err := s.View(first.RequestID, testTime.Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			_, req, _, _, err := dialog.Lookup(dir, view.DialogID)
			if err != nil {
				t.Fatal(err)
			}
			test.mutate(&req)
			if _, err := s.BindTool(call.toolIdentity(), "test-binding", req, testTime.Add(time.Second)); err == nil {
				t.Fatal("mismatched dialog identity was accepted")
			}
		})
	}
}
