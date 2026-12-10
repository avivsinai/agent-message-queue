package board

import (
	"errors"
	"testing"
)

func TestDecodeCoderRemovalRequest(t *testing.T) {
	valid := `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question"}`
	got, ok := decodeAnswer([]byte(valid))
	if !ok || got.Action != ActionRemoveCoder || got.Session != "alpha" || got.Handle != "worker-1" || got.Kind != "question" {
		t.Fatalf("valid removal = %+v, %v", got, ok)
	}
	for _, tc := range []struct {
		name, body string
	}{
		{name: "missing kind", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1"}`},
		{name: "wrong kind", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"todo"}`},
		{name: "reserved owner", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"user","kind":"question"}`},
		{name: "invalid action id", body: `{"action":"team.coder.remove.request","action_id":"bad","session":"alpha","handle":"worker-1","kind":"question"}`},
		{name: "invalid session", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"INVALID","handle":"worker-1","kind":"question"}`},
		{name: "missing session", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","handle":"worker-1","kind":"question"}`},
		{name: "base session", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"","handle":"worker-1","kind":"question"}`},
		{name: "client text", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question","text":"remove now"}`},
		{name: "client context", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question","context":{"lead":"spoof"}}`},
		{name: "client lead", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question","lead":"spoof"}`},
		{name: "generation", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question","generation":"1"}`},
		{name: "model", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question","model":"fast"}`},
		{name: "current model", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question","current_model":"opus"}`},
		{name: "labels", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question","labels":["spoof"]}`},
		{name: "extra argv", body: `{"action":"team.coder.remove.request","action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","kind":"question","argv":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := decodeAnswer([]byte(tc.body)); ok {
				t.Fatal("invalid removal request decoded")
			}
		})
	}
}

func TestCoderRemovalJournalPreservesCheckedScope(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	q := AnswerRequest{Action: ActionRemoveCoder, ActionID: ownerSendStoreActionID("abc123abc123"), Session: "alpha", Handle: "worker-1", Kind: "question"}
	scope := OwnerModelChange{Session: q.Session, Handle: q.Handle, Lead: "captain", IdentityObservedAt: "2026-12-10T12:00:00.123456789Z", RecordCreatedUTC: "2026-12-10T11:00:00Z"}
	if _, replay, err := store.ReserveOwnerCoderRemoval(q, scope); err != nil || replay {
		t.Fatalf("reserve: replay %v, err %v", replay, err)
	}
	pending, found, err := store.FindOwnerCoderRemoval(scope)
	if err != nil || !found || pending.State != OwnerActionPending || pending.ActionID != q.ActionID {
		t.Fatalf("pending target lookup = %+v, found %v, err %v", pending, found, err)
	}
	result := AnswerResult{ActionID: q.ActionID, ID: "message-1", Recipient: "captain", Thread: "p2p/captain__user"}
	if err := store.CommitOwnerAction(q, OwnerActionPending, OwnerSendSent, result, nil, false); err != nil {
		t.Fatal(err)
	}
	saved, found, err := store.LookupOwnerAction(q)
	if err != nil || !found {
		t.Fatalf("lookup: found %v, err %v", found, err)
	}
	scope, valid := CoderRemovalScope(saved.Payload)
	if !valid || scope.Session != "alpha" || scope.Handle != "worker-1" || scope.Lead != "captain" || saved.State != OwnerSendSent {
		t.Fatalf("saved scope = %+v, state %q", scope, saved.State)
	}
	sent, found, err := store.FindOwnerCoderRemoval(scope)
	if err != nil || !found || sent.State != OwnerSendSent || sent.Result.ID != "message-1" {
		t.Fatalf("sent target lookup = %+v, found %v, err %v", sent, found, err)
	}
	for _, different := range []OwnerModelChange{
		{Session: "beta", Handle: scope.Handle, Lead: scope.Lead, IdentityObservedAt: scope.IdentityObservedAt, RecordCreatedUTC: scope.RecordCreatedUTC},
		{Session: scope.Session, Handle: "other", Lead: scope.Lead, IdentityObservedAt: scope.IdentityObservedAt, RecordCreatedUTC: scope.RecordCreatedUTC},
		{Session: scope.Session, Handle: scope.Handle, Lead: scope.Lead, IdentityObservedAt: "2026-12-10T12:01:00Z", RecordCreatedUTC: scope.RecordCreatedUTC},
		{Session: scope.Session, Handle: scope.Handle, Lead: scope.Lead, IdentityObservedAt: scope.IdentityObservedAt, RecordCreatedUTC: "2026-12-10T11:01:00Z"},
	} {
		if _, found, err := store.FindOwnerCoderRemoval(different); err != nil || found {
			t.Fatalf("different generation lookup %+v: found %v, err %v", different, found, err)
		}
	}
	changed := q
	changed.Handle = "other"
	if _, _, err := store.LookupOwnerAction(changed); !errors.Is(err, ErrOwnerActionConflict) {
		t.Fatalf("changed request error = %v", err)
	}
}

func TestTeamCanRemoveCoder(t *testing.T) {
	page := TeamSessionPage{Session: "alpha", OwnerSendHandle: "captain", LeadSession: &teamAgentFace{Handle: "captain", Role: "lead"}}
	for _, tc := range []struct {
		name, handle, role string
		want               bool
	}{
		{name: "coder", handle: "worker", role: "coder", want: true},
		{name: "consultant", handle: "worker", role: "consultant"},
		{name: "lead", handle: "captain", role: "lead"},
		{name: "reserved user", handle: "user", role: "coder"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := teamCanRemoveCoder(page, teamAgentFace{Handle: tc.handle, Role: tc.role}); got != tc.want {
				t.Fatalf("eligibility = %v, want %v", got, tc.want)
			}
		})
	}
	if teamCanRemoveCoder(TeamSessionPage{}, teamAgentFace{Handle: "worker", Role: "coder"}) {
		t.Fatal("a missing lead permits removal")
	}
	if teamCanRemoveCoder(TeamSessionPage{Session: "alpha", LeadSession: &teamAgentFace{Handle: "captain", Role: "lead"}}, teamAgentFace{Handle: "worker", Role: "coder"}) {
		t.Fatal("a fallback lead permits removal without the owner lead binding")
	}
	page.RecordReadError = true
	if teamCanRemoveCoder(page, teamAgentFace{Handle: "worker", Role: "coder"}) {
		t.Fatal("an unreadable record permits removal")
	}
}

func TestRemovableTeamRole(t *testing.T) {
	for _, role := range []string{"lead", "coordinator", "consultant", "user", "", "Coder"} {
		if removableTeamRole(role) {
			t.Errorf("role %q must not be removable", role)
		}
	}
	if !removableTeamRole("coder") {
		t.Fatal("coder must be removable")
	}
}
