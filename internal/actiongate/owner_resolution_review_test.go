package actiongate

import (
	"errors"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func TestGateDeniedRequestWithBoundDialogStaysDenied(t *testing.T) {
	for _, channel := range []string{dialog.ByBuzz, dialog.ByBoard} {
		t.Run(channel, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("denied-dialog")
			first, err := s.Prepare(call, testTime)
			if err != nil {
				t.Fatal(err)
			}
			dir := openDialog(t, s, call, first.RequestID, channel, testTime.Add(time.Second))
			if err := s.DenyTool(first.RequestID, call.ToolCallID, "approval timed out", testTime.Add(2*time.Second)); err != nil {
				t.Fatal(err)
			}
			var auth Authorization
			if channel == dialog.ByBuzz {
				resolveDialog(t, dir, mustDialogID(t, s, first.RequestID), channel, true, testTime.Add(3*time.Second))
				auth, err = s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(4*time.Second))
				if err == nil || auth.Decision == gate.Allow {
					t.Fatalf("late owner approval reopened denial: %+v, %v", auth, err)
				}
			} else {
				auth, err = s.RecordBoardDenial(first.RequestID, call.ToolCallID, "late-board", boardToolDigest(t, s, first.RequestID, testTime), testTime.Add(4*time.Second))
				if !errors.Is(err, ErrBoardDecisionConflict) || auth.Decision != gate.Deny {
					t.Fatalf("late board denial = %+v, %v", auth, err)
				}
				_, _, answer, resolved, lookupErr := dialog.Lookup(dir, mustDialogID(t, s, first.RequestID))
				if lookupErr != nil || answer != nil || resolved != nil {
					t.Fatalf("late board denial published evidence: answer=%+v resolved=%+v err=%v", answer, resolved, lookupErr)
				}
			}
			view, viewErr := s.View(first.RequestID, testTime.Add(4*time.Second))
			if viewErr != nil || view.Status != Denied {
				t.Fatalf("gate denial changed: %+v, %v", view, viewErr)
			}
			probe, probeErr := s.Prepare(classified("denied-dialog-retry"), testTime.Add(5*time.Second))
			if probeErr != nil || probe.Decision != gate.Allow && probe.Decision != gate.Ask {
				t.Fatal(probeErr)
			}
			if probe.Decision == gate.Allow {
				t.Fatalf("late owner approval supplied a retry: %+v", probe)
			}
		})
	}
}

func TestOwnerReplayDoesNotAllowOriginalCallDuringRetry(t *testing.T) {
	s := newTestStore(t)
	call := classified("replay-original")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	retry := classified("replay-retry")
	if auth, err := s.Prepare(retry, testTime.Add(5*time.Second)); err != nil || auth.Decision != gate.Allow {
		t.Fatalf("retry = %+v, %v", auth, err)
	}
	auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(6*time.Second))
	if auth.Decision == gate.Allow {
		t.Fatalf("original owner replay allowed a different active retry: %+v, %v", auth, err)
	}
}

func TestExpiredOwnerDecisionCannotReserveExecution(t *testing.T) {
	s := newTestStore(t)
	call := classified("expired-owner-decision")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
	view, err := s.View(first.RequestID, testTime)
	if err != nil {
		t.Fatal(err)
	}
	resolveDialog(t, dir, view.DialogID, dialog.ByBuzz, true, testTime.Add(2*time.Second))
	late := view.ExpiresAt.Add(time.Second)
	if auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, late); err == nil || auth.Decision == gate.Allow {
		t.Fatalf("late owner decision = %+v, %v", auth, err)
	}
	view, err = s.View(first.RequestID, late)
	if err != nil || view.Status != Expired || view.ActiveAttempt != "" || view.EvidenceChannel != "" {
		t.Fatalf("late owner state = %+v, %v", view, err)
	}
}

func TestLateOwnerDenialClosesIdleTerminalApproval(t *testing.T) {
	s := newTestStore(t)
	call := classified("late-denial")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
	if done, err := s.FailStartedNativeTool(call.toolIdentity(), testTime.Add(2*time.Second)); err != nil || !done {
		t.Fatalf("started failure = %t, %v", done, err)
	}
	resolveDialog(t, dir, mustDialogID(t, s, first.RequestID), dialog.ByBuzz, false, testTime.Add(3*time.Second))
	auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(4*time.Second))
	if err != nil || auth.Decision != gate.Deny {
		t.Fatalf("late owner denial = %+v, %v", auth, err)
	}
	view, err := s.View(first.RequestID, testTime.Add(4*time.Second))
	if err != nil || view.Status != Denied {
		t.Fatalf("late owner denial left approval open: %+v, %v", view, err)
	}
	retry, err := s.Prepare(classified("late-denial-retry"), testTime.Add(5*time.Second))
	if err != nil || retry.Decision != gate.Ask || retry.RequestID == first.RequestID {
		t.Fatalf("late owner denial left a retry: %+v, %v", retry, err)
	}
}
