package actiongate

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func TestFinishedRequestsAndAttemptsRetireTogether(t *testing.T) {
	s := newTestStore(t)
	call := classified("retired-tool-1")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	if err := s.Finish(first.RequestID, call.ToolCallID, true, testTime.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	next := classified("retired-tool-2")
	auth, err := s.Prepare(next, testTime.Add(8*24*time.Hour))
	if err != nil || auth.Decision != gate.Ask {
		t.Fatalf("after retention = %+v, %v", auth, err)
	}
	if _, err := s.View(first.RequestID, testTime.Add(8*24*time.Hour)); err == nil {
		t.Fatal("closed request survived its retention window")
	}
}

func TestExpiredUnresolvedApprovalSurvivesRetention(t *testing.T) {
	s := newTestStore(t)
	call := classified("unresolved-tool-1")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	late := testTime.Add(8 * 24 * time.Hour)
	other := classified("unresolved-tool-2")
	auth, err := s.Prepare(other, late)
	if err != nil || auth.Decision != gate.Ask || auth.RequestID == first.RequestID {
		t.Fatalf("late unresolved decision = %+v, %v", auth, err)
	}
	record, err := s.View(first.RequestID, late)
	if err != nil || record.Status != Expired {
		t.Fatalf("unresolved request was discarded: %+v, %v", record, err)
	}
	state, err := load(s.root)
	if err != nil {
		t.Fatal(err)
	}
	if state.attempt(first.AttemptID) == nil || state.attempt(auth.AttemptID) == nil {
		t.Fatal("retention discarded an unresolved request's attempt")
	}
	if got := state.attempt(auth.AttemptID).ExpiresAt; !got.Equal(late.Add(time.Hour)) {
		t.Fatalf("fresh request expiry = %v, want %v", got, late.Add(time.Hour))
	}
}
