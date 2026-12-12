package actiongate

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

func TestStartedNativeFailureAllowsRetryBeforeSuccessSpends(t *testing.T) {
	s := newTestStore(t)
	call := classified("started-tool-1")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	other := classified("different-call")
	if done, err := s.FailStartedNativeTool(other.toolIdentity(), testTime); err != nil || done {
		t.Fatalf("different call = %t, %v", done, err)
	}
	if done, err := s.FailStartedNativeTool(call.toolIdentity(), testTime.Add(time.Second)); err != nil || !done {
		t.Fatalf("started failure = %t, %v", done, err)
	}
	retry := classified("started-tool-2")
	second, err := s.Prepare(retry, testTime.Add(2*time.Second))
	if err != nil || second.Decision != gate.Allow || second.RequestID != first.RequestID {
		t.Fatalf("failed retry = %+v, %v", second, err)
	}
	if err := s.Finish(second.RequestID, retry.ToolCallID, true, testTime.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	next := classified("started-tool-3")
	after, err := s.Prepare(next, testTime.Add(4*time.Second))
	if err != nil || after.Decision != gate.Ask || after.RequestID == first.RequestID {
		t.Fatalf("success did not spend approval: %+v, %v", after, err)
	}
}

func TestAcceptEditsStartedFailureAllowsTerminalRetry(t *testing.T) {
	s := newTestStore(t)
	call := classified("accept-edits-tool-1")
	call.PermissionMode = "acceptEdits"
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	if done, err := s.FailStartedNativeTool(call.toolIdentity(), testTime.Add(time.Second)); err != nil || !done {
		t.Fatalf("acceptEdits started failure = %t, %v", done, err)
	}
	retry := classified("accept-edits-tool-2")
	retry.PermissionMode = "acceptEdits"
	auth, err := s.Prepare(retry, testTime.Add(2*time.Second))
	if err != nil || auth.Decision != gate.Allow || auth.RequestID != first.RequestID {
		t.Fatalf("acceptEdits retry = %+v, %v", auth, err)
	}
}

func TestStartedFailureDoesNotInferApprovalWithoutTerminalDialogMode(t *testing.T) {
	for _, mode := range []string{"bypassPermissions", "dontAsk", "missing", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("mode-tool-1")
			first, err := s.Prepare(call, testTime)
			if err != nil {
				t.Fatal(err)
			}
			forcePermissionMode(t, s, first.RequestID, mode, testTime)
			call.PermissionMode = mode
			if done, err := s.FailStartedNativeTool(call.toolIdentity(), testTime.Add(time.Second)); err != nil || done {
				t.Fatalf("started failure = %t, %v", done, err)
			}
			state, err := load(s.root)
			if err != nil {
				t.Fatal(err)
			}
			request := state.Requests[first.RequestID]
			attempt := state.attempt(request.Attempt)
			if request.Status != Pending || attempt == nil || attempt.PermissionMode != mode || request.PermissionMode != mode {
				t.Fatalf("mode approval or audit mismatch: request=%+v attempt=%+v", request, attempt)
			}
		})
	}
}

func TestStartedNativeFailureDoesNotApproveDeniedRequest(t *testing.T) {
	for _, source := range []string{"DenyTool", "owner channel unavailable", "denyInvalid"} {
		t.Run(source, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("denied-tool-1")
			var first Authorization
			var err error
			switch source {
			case "DenyTool":
				first, err = s.Prepare(call, testTime)
				if err == nil {
					err = s.DenyTool(first.RequestID, call.ToolCallID, "gate refusal", testTime.Add(time.Second))
				}
			case "owner channel unavailable":
				call.Facts.OwnerChannel = ""
				first, err = s.Prepare(call, testTime)
			case "denyInvalid":
				first, err = s.denyInvalid(call, testTime)
			}
			if err != nil {
				t.Fatalf("denial setup = %+v, %v", first, err)
			}
			if done, err := s.FailStartedNativeTool(call.toolIdentity(), testTime.Add(2*time.Second)); err != nil || done {
				t.Fatalf("denied tool failure = %t, %v", done, err)
			}
			view, err := s.View(first.RequestID, testTime.Add(2*time.Second))
			if err != nil || view.Status != Denied {
				t.Fatalf("denied request was promoted: %+v, %v", view, err)
			}
			retry := classified("denied-tool-2")
			retry.Facts.OwnerChannel = "terminal"
			auth, err := s.Prepare(retry, testTime.Add(3*time.Second))
			if err != nil || auth.Decision != gate.Ask || auth.RequestID == first.RequestID {
				t.Fatalf("denial became a retry approval: %+v, %v", auth, err)
			}
		})
	}
}

func TestCancelNativeToolClosesWithoutRetry(t *testing.T) {
	for _, test := range []struct {
		name       string
		approved   bool
		wantStatus Status
	}{
		{name: "pending", wantStatus: Denied},
		{name: "approved", approved: true, wantStatus: Expired},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("cancel-tool-1")
			first, err := s.Prepare(call, testTime)
			if err != nil {
				t.Fatal(err)
			}
			if test.approved {
				approve(t, s, call, first.RequestID, "buzz")
			}
			if done, err := s.CancelNativeTool(call.toolIdentity(), testTime.Add(4*time.Second)); err != nil || !done {
				t.Fatalf("cancellation = %t, %v", done, err)
			}
			state, err := load(s.root)
			if err != nil {
				t.Fatal(err)
			}
			request := state.Requests[first.RequestID]
			attempt := state.attempt(request.Attempt)
			if request.Status != test.wantStatus || request.ActiveAttempt != "" || attempt == nil || attempt.Outcome != outcomeCanceled || attempt.Finished == nil {
				t.Fatalf("cancellation did not close exactly: request=%+v attempt=%+v", request, attempt)
			}
			retry := classified("cancel-tool-2")
			auth, err := s.Prepare(retry, testTime.Add(5*time.Second))
			if err != nil || auth.Decision != gate.Ask || auth.RequestID == first.RequestID {
				t.Fatalf("cancellation became a retry approval: %+v, %v", auth, err)
			}
		})
	}
}

func TestApprovalAllowsAtMostThreeExecutionReservations(t *testing.T) {
	s := newTestStore(t)
	call := classified("capped-tool-1")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	if done, err := s.FailStartedNativeTool(call.toolIdentity(), testTime); err != nil || !done {
		t.Fatalf("first failure = %t, %v", done, err)
	}
	for index, id := range []string{"capped-tool-2", "capped-tool-3"} {
		retry := classified(id)
		auth, err := s.Prepare(retry, testTime.Add(time.Duration(index+1)*time.Second))
		if err != nil || auth.Decision != gate.Allow {
			t.Fatalf("retry %d = %+v, %v", index+2, auth, err)
		}
		if err := s.Finish(first.RequestID, id, false, testTime.Add(time.Duration(index+2)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	fourth := classified("capped-tool-4")
	retry, err := s.Prepare(fourth, testTime.Add(4*time.Second))
	if err != nil || retry.Decision != gate.Ask || retry.RequestID == first.RequestID {
		t.Fatalf("fourth execution reused approval: %+v, %v", retry, err)
	}
}

func TestRepeatedPreToolEventKeepsActiveAttemptIdentity(t *testing.T) {
	s := newTestStore(t)
	call := classified("repeat-tool-1")
	if _, err := s.Prepare(call, testTime); err != nil {
		t.Fatal(err)
	}
	if done, err := s.FailStartedNativeTool(call.toolIdentity(), testTime); err != nil || !done {
		t.Fatalf("first failure = %t, %v", done, err)
	}
	retry := classified("repeat-tool-2")
	auth, err := s.Prepare(retry, testTime.Add(time.Second))
	if err != nil || auth.Decision != gate.Allow {
		t.Fatalf("first retry = %+v, %v", auth, err)
	}
	again, err := s.Prepare(retry, testTime.Add(2*time.Second))
	if err != nil || again.Decision != gate.Allow || again.AttemptID != auth.AttemptID {
		t.Fatalf("replayed execution changed its attempt: %+v, %v", again, err)
	}
	state, err := load(s.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Attempts) != 2 {
		t.Fatalf("one execution recorded more than once: %+v", state.Attempts)
	}
}
