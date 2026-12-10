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
