package actiongate

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func TestUnrelatedTransactionClosesExpiredExecution(t *testing.T) {
	s := newTestStore(t)
	call := classified("unrelated-expiry")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	later := first.ExpiresAt.Add(30 * 24 * time.Hour)
	other := classified("unrelated-expiry-other")
	other.Facts.ToolInput = json.RawMessage(`{"command":"gh pr merge 99"}`)
	other.Match, _ = gate.Decide(other.Policy, other.Facts)
	if _, err := s.Prepare(other, later); err != nil {
		t.Fatal(err)
	}
	view, err := s.View(first.RequestID, later)
	if err != nil || view.Status != Expired || view.ActiveAttempt != "" {
		t.Fatalf("expired execution = %+v, %v", view, err)
	}
	state, err := load(s.root)
	if err != nil {
		t.Fatal(err)
	}
	if attempt := state.attempt(view.Attempt); attempt == nil || attempt.Outcome != outcomeNoResult {
		t.Fatalf("expired execution audit = %+v", attempt)
	}
}

func TestBackwardClockCannotReuseFailedApproval(t *testing.T) {
	t.Run("retry", func(t *testing.T) {
		s := newTestStore(t)
		call := classified("backward-retry")
		first, err := s.Prepare(call, testTime)
		if err != nil {
			t.Fatal(err)
		}
		approve(t, s, call, first.RequestID, dialog.ByBuzz)
		if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(5*time.Second)); err != nil {
			t.Fatal(err)
		}
		retry := call
		retry.ToolCallID = "backward-retry-call"
		if auth, err := s.Prepare(retry, testTime.Add(4*time.Second)); err == nil || auth.Decision == gate.Allow {
			t.Fatalf("backward retry = %+v, %v", auth, err)
		}
	})
	t.Run("completion", func(t *testing.T) {
		s := newTestStore(t)
		call := classified("backward-completion")
		first, err := s.Prepare(call, testTime)
		if err != nil {
			t.Fatal(err)
		}
		approve(t, s, call, first.RequestID, dialog.ByBuzz)
		if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(5*time.Second)); err != nil {
			t.Fatal(err)
		}
		if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(4*time.Second)); err == nil {
			t.Fatal("backward completion rewrote the recorded attempt")
		}
	})
}

func TestExpiryClosesUnresolvedApprovalAndRequiresFreshOwner(t *testing.T) {
	for _, test := range []struct {
		name     string
		approved bool
		failed   bool
	}{
		{name: "pending native question"},
		{name: "approved without a result", approved: true},
		{name: "failed retry expired", approved: true, failed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("expiry-tool")
			first, err := s.Prepare(call, testTime)
			if err != nil || first.Decision != gate.Ask {
				t.Fatalf("first request = %+v, %v", first, err)
			}
			if test.approved {
				approve(t, s, call, first.RequestID, dialog.ByBuzz)
			}
			if test.failed {
				if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(4*time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			retry := call
			retry.ToolCallID = "expiry-tool-retry"
			wantBefore := gate.Deny
			if test.failed {
				wantBefore = gate.Allow
			}
			before, err := s.Prepare(retry, first.ExpiresAt.Add(-time.Second))
			if err != nil || before.Decision != wantBefore {
				t.Fatalf("pre-expiry attempt = %+v, %v, want %s", before, err, wantBefore)
			}
			if test.failed {
				if err := s.Finish(first.RequestID, retry.ToolCallID, false, first.ExpiresAt.Add(-time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			after, err := s.Prepare(retry, first.ExpiresAt.Add(time.Second))
			if err != nil || after.Decision != gate.Ask || after.RequestID == first.RequestID {
				t.Fatalf("post-expiry attempt = %+v, %v", after, err)
			}
			old, err := s.View(first.RequestID, first.ExpiresAt.Add(time.Second))
			if err != nil || old.Status != Expired || old.ActiveAttempt != "" {
				t.Fatalf("expired request = %+v, %v", old, err)
			}
			state, err := load(s.root)
			if err != nil {
				t.Fatal(err)
			}
			attempt := state.attempt(old.Attempt)
			if attempt == nil {
				t.Fatal("approval has no current audit attempt")
			}
			wantOutcome := "no_result"
			if test.failed {
				wantOutcome = "failed"
			}
			if attempt.Outcome != wantOutcome {
				t.Fatalf("expired audit outcome = %q, want %q", attempt.Outcome, wantOutcome)
			}
			if test.failed {
				return
			}
			var done bool
			if test.approved {
				done, err = s.FinishTool(call.toolIdentity(), true, first.ExpiresAt.Add(2*time.Second))
			} else {
				done, err = s.CompleteNativeTool(call.toolIdentity(), true, first.ExpiresAt.Add(2*time.Second))
			}
			if err != nil || !done {
				t.Fatalf("late exact result = %t, %v", done, err)
			}
			settled, err := s.View(first.RequestID, first.ExpiresAt.Add(2*time.Second))
			if err != nil || settled.Status != Spent || settled.SpentAt == nil {
				t.Fatalf("late result did not settle original request: %+v, %v", settled, err)
			}
			if test.approved && settled.EvidenceChannel != "buzz" {
				t.Fatalf("late result replaced owner evidence: %+v", settled)
			}
		})
	}
}
