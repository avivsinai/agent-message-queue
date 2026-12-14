package actiongate

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func externalExpiryCall(id string) Call {
	call := classified(id)
	call.PermissionMode = "bypassPermissions"
	call.Facts.OwnerChannel = "external"
	call.OwnerPubKey = strings.Repeat("1", 64)
	call.AgentPubKey = strings.Repeat("2", 64)
	return call
}

func TestTerminalApprovalCannotCrossIntoNoPromptMode(t *testing.T) {
	s := newTestStore(t)
	call := classified("terminal-approval-1")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
	resolveDialog(t, dir, mustDialogID(t, s, first.RequestID), dialog.ByBuzz, true, testTime.Add(2*time.Second))
	if auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(3*time.Second)); err != nil || auth.Decision != gate.Allow {
		t.Fatalf("terminal approval = %+v, %v", auth, err)
	}
	if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	retry := externalExpiryCall("terminal-approval-2")
	verified := false
	auth, err := s.PrepareExternal(retry, testTime.Add(5*time.Second), func(Request, dialog.Request, nostr.Event, time.Time, time.Time) error {
		verified = true
		return nil
	})
	if err != nil || auth.Decision != gate.Deny || verified {
		t.Fatalf("cross-mode retry = %+v, verifier called %t, %v", auth, verified, err)
	}
}

func TestExternalApprovalExpiryUsesTransactionClock(t *testing.T) {
	for _, idle := range []bool{false, true} {
		name := "pending"
		if idle {
			name = "idle approved"
		}
		t.Run(name, func(t *testing.T) {
			s := newTestStore(t)
			call := externalExpiryCall("external-expiry-1")
			first, err := s.PrepareExternal(call, testTime, func(Request, dialog.Request, nostr.Event, time.Time, time.Time) error { return nil })
			if err != nil || first.Decision != gate.Ask {
				t.Fatalf("first external request = %+v, %v", first, err)
			}
			req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Session: call.Facts.Session, Tool: call.Facts.ToolName,
				OpenedAt: testTime, ExpiresAt: first.ExpiresAt, Complete: true, ApprovalRequest: first.RequestID, ToolCallID: call.ToolCallID,
				Options: []dialog.Option{{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce}, {N: 2, Label: "Deny", Value: "deny", Deny: true, Scope: dialog.ScopeOnce}}}
			req.Text = dialog.ExternalCommandText(req, "$ gh pr merge 42")
			if err := binding.WriteNamed(binding.Binding{Name: "fixture", Carrier: binding.CarrierNative, Harness: "claude",
				Root: t.TempDir(), Target: "fixture-target", NativeSession: call.Facts.Session, BoundAt: testTime.Format(time.RFC3339)}); err != nil {
				t.Fatal(err)
			}
			dir, err := dialog.DirFor("fixture")
			if err != nil {
				t.Fatal(err)
			}
			if err := dialog.Open(dir, req); err != nil {
				t.Fatal(err)
			}
			if err := s.BindDialog(first.RequestID, call.ToolCallID, "fixture", req, call.Facts.ToolInput, testTime); err != nil {
				t.Fatal(err)
			}
			retry := externalExpiryCall("external-expiry-2")
			if idle {
				post := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
				created := testTime.Add(time.Second)
				event := nostr.Event{Kind: 9, Content: req.Text, CreatedAt: nostr.Timestamp(created.Unix()),
					Tags: nostr.Tags{{"h", "channel"}, {"e", post, "", "reply"}}}
				if err := event.Sign(nostr.SecretKey{7}); err != nil {
					t.Fatal(err)
				}
				raw, _ := event.MarshalJSON()
				if won, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: 1, By: dialog.ByBuzz, At: created,
					Event: event.ID.Hex(), SignedEvent: raw, ReceivedAt: created, Agent: "agent", Channel: "channel", PostEvent: post}); err != nil || !won {
					t.Fatalf("signed answer = %t, %v", won, err)
				}
				auth, err := s.PrepareExternal(retry, testTime.Add(2*time.Second), func(Request, dialog.Request, nostr.Event, time.Time, time.Time) error { return nil })
				if err != nil || auth.Decision != gate.Allow {
					t.Fatalf("signed retry = %+v, %v", auth, err)
				}
				if err := s.Finish(first.RequestID, retry.ToolCallID, false, testTime.Add(3*time.Second)); err != nil {
					t.Fatal(err)
				}
				retry = externalExpiryCall("external-expiry-3")
			}
			afterExpiry := first.ExpiresAt.Add(time.Nanosecond)
			auth, err := s.PrepareExternal(retry, afterExpiry, func(Request, dialog.Request, nostr.Event, time.Time, time.Time) error { return nil })
			if err != nil || auth.Decision == gate.Allow {
				t.Fatalf("expired retry = %+v, %v", auth, err)
			}
			original, err := s.View(first.RequestID, afterExpiry)
			if err != nil || original.Status != Expired {
				t.Fatalf("original request = %+v, %v", original, err)
			}
		})
	}
}

func TestExternalApprovalRunsWithIncompleteDirectorySnapshot(t *testing.T) {
	policy, seat, facts := fingerprintFixture()
	facts.ToolInput = json.RawMessage(`{"command":"rm -rf build/*"}`)
	facts.Repository.ResolvedWorktree = facts.Repository.Worktree
	facts.ResolvedDirectories = map[string]gate.ResolvedDirectory{"/workspace/seat/subdir/build/*": {}}
	facts.DirectoryResolutionComplete = false
	facts.OwnerChannel = "external"
	call := Call{Actor: seat, Policy: policy, Facts: facts, ToolCallID: "tool-incomplete-external-1", PermissionMode: "bypassPermissions",
		OwnerPubKey: strings.Repeat("1", 64), AgentPubKey: strings.Repeat("2", 64)}
	call.Match, _ = gate.Decide(policy, facts)
	s := newTestStore(t)
	verifier := func(Request, dialog.Request, nostr.Event, time.Time, time.Time) error { return nil }
	first, err := s.PrepareExternal(call, testTime, verifier)
	if err != nil || first.Decision != gate.Ask {
		t.Fatalf("first external request = %+v, %v", first, err)
	}
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Session: call.Facts.Session, Tool: call.Facts.ToolName,
		OpenedAt: testTime, ExpiresAt: first.ExpiresAt, Complete: true, ApprovalRequest: first.RequestID, ToolCallID: call.ToolCallID,
		Options: []dialog.Option{{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce}, {N: 2, Label: "Deny", Value: "deny", Deny: true, Scope: dialog.ScopeOnce}}}
	req.Text = dialog.ExternalCommandText(req, "$ rm -rf build/*")
	if err := binding.WriteNamed(binding.Binding{Name: "fixture", Carrier: binding.CarrierNative, Harness: "claude",
		Root: t.TempDir(), Target: "fixture-target", NativeSession: call.Facts.Session, BoundAt: testTime.Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor("fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	if err := s.BindDialog(first.RequestID, call.ToolCallID, "fixture", req, call.Facts.ToolInput, testTime); err != nil {
		t.Fatal(err)
	}
	post := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	created := testTime.Add(time.Second)
	event := nostr.Event{Kind: 9, Content: req.Text, CreatedAt: nostr.Timestamp(created.Unix()), Tags: nostr.Tags{{"h", "channel"}, {"e", post, "", "reply"}}}
	if err := event.Sign(nostr.SecretKey{7}); err != nil {
		t.Fatal(err)
	}
	raw, _ := event.MarshalJSON()
	if won, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: 1, By: dialog.ByBuzz, At: created,
		Event: event.ID.Hex(), SignedEvent: raw, ReceivedAt: created, Agent: "agent", Channel: "channel", PostEvent: post}); err != nil || !won {
		t.Fatalf("signed answer = %t, %v", won, err)
	}
	retry := call
	retry.ToolCallID = "tool-incomplete-external-2"
	authorization, err := s.PrepareExternal(retry, testTime.Add(2*time.Second), verifier)
	if err != nil || authorization.Decision != gate.Allow {
		t.Fatalf("first approved external execution = %+v, %v; want allow", authorization, err)
	}
}
