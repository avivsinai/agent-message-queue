package actiongate

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func TestSessionScopedOwnerChoiceCannotApproveOnce(t *testing.T) {
	s := newTestStore(t)
	call := classified("tool-session-choice")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor("test-binding")
	if err != nil {
		t.Fatal(err)
	}
	req := dialog.Request{ID: dialog.NewID(), Harness: call.Facts.Harness, Session: call.Facts.Session, Tool: call.Facts.ToolName,
		Text: "Review exact tool input", OpenedAt: testTime, ApprovalRequest: first.RequestID, ToolCallID: call.ToolCallID,
		Options: []dialog.Option{{N: 1, Value: "allow_session", Label: "Allow this session", Scope: dialog.ScopeSession}, {N: 2, Value: "deny", Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	if err := s.BindDialog(first.RequestID, call.ToolCallID, "test-binding", req, call.Facts.ToolInput, testTime); err != nil {
		t.Fatal(err)
	}
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.Resolve(dir, dialog.Resolved{ID: req.ID, Outcome: dialog.OutcomeAllowed, Label: "Allow this session", By: dialog.ByBuzz, At: testTime.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(time.Second))
	if err == nil || auth.Decision == gate.Allow || !strings.Contains(err.Error(), "allow-once") {
		t.Fatalf("session choice became exact approval: %+v, %v", auth, err)
	}
}

func TestDigestOnlyCompletionCannotGuessBetweenActiveCalls(t *testing.T) {
	s := newTestStore(t)
	call := classified("tool-one")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, "buzz")
	changed := classified("tool-two")
	changed.Policy.ApprovalTTLSeconds = 60
	changed.Match, _ = gate.Decide(changed.Policy, changed.Facts)
	if _, err := s.Prepare(changed, testTime.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	second, err := s.Prepare(changed, testTime.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, changed, second.RequestID, "buzz")
	identity := ToolIdentity{Actor: "seat", Session: "session-1", Harness: "claude", ToolName: "Bash", Input: call.Facts.ToolInput}
	if done, err := s.FinishTool(identity, true, testTime.Add(2*time.Second)); err == nil || done {
		t.Fatalf("ambiguous completion = %v, %v; want refusal", done, err)
	}
}

func TestDifferentRetryRejectsOriginalReplayAndAcceptsDigestCompletion(t *testing.T) {
	s := newTestStore(t)
	call := classified("tool-one")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, "buzz")
	if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	retryCall := classified("tool-two")
	retry, err := s.Prepare(retryCall, testTime.Add(2*time.Second))
	if err != nil || retry.Decision != gate.Allow {
		t.Fatalf("retry = %+v, %v", retry, err)
	}
	replayed, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(3*time.Second))
	if err == nil || replayed.Decision == gate.Allow {
		t.Fatalf("original dialog replay allowed a different active retry: %+v, %v", replayed, err)
	}
	identity := ToolIdentity{Actor: "seat", Session: "session-1", Harness: "claude", ToolName: "Bash", Input: retryCall.Facts.ToolInput}
	if done, err := s.FinishTool(identity, true, testTime.Add(4*time.Second)); err != nil || !done {
		t.Fatalf("digest completion = %v, %v", done, err)
	}
	state, err := load(s.root)
	if err != nil {
		t.Fatal(err)
	}
	r := state.Requests[first.RequestID]
	a := state.attempt(retry.AttemptID)
	if r.ToolCallID != call.ToolCallID || a.ToolCall != retryCall.ToolCallID || r.Status != Spent {
		t.Fatalf("owner or retry identity changed: request=%+v attempt=%+v", r, a)
	}
}
