package actiongate

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

var testTime = time.Date(2026, 12, 9, 18, 0, 0, 0, time.UTC)

const testPullRequestHead = "0123456789abcdef0123456789abcdef01234567"

func newTestStore(t *testing.T) *Store {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	base := t.TempDir()
	identity, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(base, identity)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := QueueRootScope(base, "")
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(root, scope)
}

func classified(toolCallID string) Call {
	work := filepath.Join("/tmp", "approval-fixture")
	facts := gate.Facts{
		Session: "session-1", Harness: "claude", ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"gh pr merge 42 --repo github.com/example/project --match-head-commit 0123456789abcdef0123456789abcdef01234567","description":"do-not-store-this-secret"}`),
		Cwd:       work, OwnerChannel: "terminal",
		Repository: gate.Repository{Worktree: work, CurrentBranch: "feature/test", Remotes: map[string]string{"origin": "https://example.invalid/owner/repo.git"}, DefaultBranches: map[string]string{"origin": "main"}, TagsComplete: true},
	}
	policy := gate.Policy{Enabled: true}
	result, _ := gate.Decide(policy, facts)
	facts.PullRequestTarget = result.PullRequest.Target
	facts.PullRequestRepo = result.PullRequest.Repo
	facts.PullRequestHead = result.PullRequest.Head
	return Call{Actor: "seat", Policy: policy, Facts: facts, Match: result, ToolCallID: toolCallID, PermissionMode: "default"}
}

func openDialog(t *testing.T, store *Store, call Call, id string, channel string, at time.Time) string {
	t.Helper()
	dir, err := dialog.DirFor("test-binding")
	if err != nil {
		t.Fatal(err)
	}
	req := dialog.Request{ID: dialog.NewID(), Harness: call.Facts.Harness, Session: call.Facts.Session, Tool: call.Facts.ToolName,
		Text: "Review exact tool input", OpenedAt: at, PID: os.Getpid(), ApprovalRequest: id, ToolCallID: call.ToolCallID,
		Options: []dialog.Option{{N: 1, Value: "allow", Label: "Allow once", Scope: dialog.ScopeOnce}, {N: 2, Value: "deny", Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	if err := store.BindDialog(id, call.ToolCallID, "test-binding", req, call.Facts.ToolInput, at); err != nil {
		t.Fatal(err)
	}
	return dir
}

func resolveDialog(t *testing.T, dir, id string, channel string, approved bool, at time.Time) {
	t.Helper()
	if channel == dialog.ByBuzz {
		if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
			t.Fatal(err)
		}
	}
	outcome, label := dialog.OutcomeAllowed, "Allow once"
	if !approved {
		outcome, label = dialog.OutcomeDenied, "Deny"
	}
	evidence := dialog.Resolved{ID: id, By: channel, Outcome: outcome, Label: label, At: at}
	if _, err := dialog.RecordOwnerDecision(dir, evidence); err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.Resolve(dir, evidence); err != nil {
		t.Fatal(err)
	}
}

func approve(t *testing.T, store *Store, call Call, id, channel string) Authorization {
	t.Helper()
	dir := openDialog(t, store, call, id, channel, testTime.Add(time.Second))
	req, err := store.View(id, testTime)
	if err != nil {
		t.Fatal(err)
	}
	resolveDialog(t, dir, req.DialogID, channel, true, testTime.Add(2*time.Second))
	auth, err := store.ResolveOwner(id, call.ToolCallID, testTime.Add(3*time.Second))
	if err != nil || auth.Decision != gate.Allow {
		t.Fatalf("owner approval = %+v, %v", auth, err)
	}
	return auth
}

func mustDialogID(t *testing.T, store *Store, id string) string {
	t.Helper()
	view, err := store.View(id, testTime)
	if err != nil {
		t.Fatal(err)
	}
	return view.DialogID
}

func TestApprovalRetryUsesLivePermissionMode(t *testing.T) {
	for _, test := range []struct {
		mode  string
		allow bool
	}{{mode: "default", allow: true}, {mode: "bypassPermissions"}} {
		t.Run(test.mode, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("live-permission-mode")
			call.PermissionMode = "default"
			first, err := s.Prepare(call, testTime)
			if err != nil {
				t.Fatal(err)
			}
			dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
			resolveDialog(t, dir, mustDialogID(t, s, first.RequestID), dialog.ByBuzz, true, testTime.Add(2*time.Second))
			if auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(3*time.Second)); err != nil || auth.Decision != gate.Allow {
				t.Fatalf("default approval = %+v, %v", auth, err)
			}
			if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(4*time.Second)); err != nil {
				t.Fatal(err)
			}
			retry := classified("live-permission-mode-retry")
			retry.PermissionMode = test.mode
			auth, err := s.Prepare(retry, testTime.Add(5*time.Second))
			if err != nil || (auth.Decision == gate.Allow) != test.allow {
				t.Fatalf("live mode %s retry = %+v, %v", test.mode, auth, err)
			}
		})
	}
}

func TestApprovalSuccessSpendsApproval(t *testing.T) {
	s := newTestStore(t)
	call := classified("tool-1")
	first, err := s.Prepare(call, testTime)
	if err != nil || first.Decision != gate.Ask {
		t.Fatalf("first preparation = %+v, %v", first, err)
	}
	if first.Fingerprint == "" || first.RequestID == "" || first.ExpiresAt.Sub(testTime) != time.Hour {
		t.Fatalf("bounded first request = %+v", first)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	other := classified("tool-2")
	busy, err := s.Prepare(other, testTime.Add(4*time.Second))
	if err != nil || busy.Decision != gate.Deny || busy.Reason != "execution already active" {
		t.Fatalf("concurrent execution = %+v, %v", busy, err)
	}
	if err := s.Finish(first.RequestID, call.ToolCallID, true, testTime.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	view, err := s.View(first.RequestID, testTime.Add(5*time.Second))
	if err != nil || view.Status != Spent || view.ActiveAttempt != "" {
		t.Fatalf("spent request = %+v, %v", view, err)
	}
	next := classified("tool-3")
	fresh, err := s.Prepare(next, testTime.Add(6*time.Second))
	if err != nil || fresh.Decision != gate.Ask || fresh.RequestID == first.RequestID {
		t.Fatalf("spent approval reused = %+v, %v", fresh, err)
	}
}

func TestFailedRetryReusesApprovalOnlyWithinTTL(t *testing.T) {
	s := newTestStore(t)
	call := classified("tool-1")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	retry := classified("tool-2")
	retry.Facts.OwnerChannel = "" // a previously verified failure needs no new owner dialog
	retry.Match, _ = gate.Decide(retry.Policy, retry.Facts)
	auth, err := s.Prepare(retry, testTime.Add(10*time.Second))
	if err != nil || auth.Decision != gate.Allow || auth.RequestID != first.RequestID {
		t.Fatalf("failed retry = %+v, %v", auth, err)
	}
	if err := s.Finish(first.RequestID, retry.ToolCallID, false, first.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	late := classified("tool-3")
	late.Match, _ = gate.Decide(late.Policy, late.Facts)
	after, err := s.Prepare(late, first.ExpiresAt)
	if err != nil || after.Decision != gate.Ask || after.RequestID == first.RequestID {
		t.Fatalf("expired retry = %+v, %v", after, err)
	}
	old, err := s.View(first.RequestID, first.ExpiresAt)
	if err != nil || old.Status != Expired {
		t.Fatalf("expired approval = %+v, %v", old, err)
	}
}

func TestDeniedAndChangedInputNeverReuseApproval(t *testing.T) {
	s := newTestStore(t)
	call := classified("tool-1")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
	req, err := s.View(first.RequestID, testTime)
	if err != nil {
		t.Fatal(err)
	}
	resolveDialog(t, dir, req.DialogID, dialog.ByBuzz, false, testTime.Add(2*time.Second))
	if auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(3*time.Second)); err != nil || auth.Decision != gate.Deny {
		t.Fatalf("owner denial = %+v, %v", auth, err)
	}
	changed := classified("tool-2")
	changed.Facts.ToolInput = json.RawMessage(`{"command":"gh pr merge 42","owner_approved":true}`)
	changed.Match, _ = gate.Decide(changed.Policy, changed.Facts)
	auth, err := s.Prepare(changed, testTime.Add(4*time.Second))
	if err != nil || auth.Decision != gate.Ask || auth.Decision == gate.Allow {
		t.Fatalf("agent text authorized an action: %+v, %v", auth, err)
	}
}

func TestExpiredUndecidedRequestDoesNotBlockNextDialog(t *testing.T) {
	s := newTestStore(t)
	first := classified("expired-dialog-first")
	if _, err := s.Prepare(first, testTime); err != nil {
		t.Fatal(err)
	}
	later := testTime.Add(2 * time.Hour)
	second := classified("expired-dialog-second")
	if auth, err := s.Prepare(second, later); err != nil || auth.Decision != gate.Ask {
		t.Fatalf("second request = %+v, %v", auth, err)
	}
	identity := second.toolIdentity()
	identity.ToolCallID = ""
	request, found, err := s.PendingDialog(identity, later.Add(time.Second))
	if err != nil || !found || request.ToolCallID != second.ToolCallID {
		t.Fatalf("second pending dialog = %+v, %t, %v", request, found, err)
	}
}

func TestPendingRejectsAnotherCallAndUnverifiedBuzz(t *testing.T) {
	s := newTestStore(t)
	first, err := s.Prepare(classified("tool-1"), testTime)
	if err != nil {
		t.Fatal(err)
	}
	other := classified("tool-2")
	busy, err := s.Prepare(other, testTime)
	if err != nil || busy.Decision != gate.Deny || busy.Reason != "owner decision pending on another call" {
		t.Fatalf("second pending call = %+v, %v", busy, err)
	}
	call := classified("tool-1")
	dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
	req, err := s.View(first.RequestID, testTime)
	if err != nil {
		t.Fatal(err)
	}
	// A signal that looks like Buzz but has no verified owner record is not evidence.
	resolveDialog(t, dir, req.DialogID, dialog.ByBuzz, true, testTime.Add(2*time.Second))
	// Remove the fixture record that resolveDialog writes. The resolved file remains.
	if err := os.Remove(filepath.Join(dir, "owner.json")); err != nil {
		t.Fatal(err)
	}
	if auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(3*time.Second)); err == nil || auth.Decision != gate.Deny {
		t.Fatalf("unverified Buzz = %+v, %v", auth, err)
	}
}

func TestStateFailureDenies(t *testing.T) {
	t.Run("corrupt", func(t *testing.T) {
		s := newTestStore(t)
		if _, err := s.Prepare(classified("tool-1"), testTime); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(s.root.Base(), statePath)
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		auth, err := s.Prepare(classified("tool-1"), testTime)
		if err == nil || auth.Decision != gate.Deny {
			t.Fatalf("corrupt state = %+v, %v", auth, err)
		}
	})
	t.Run("write", func(t *testing.T) {
		s := newTestStore(t)
		s.root.SetSyncDirFaultForTest(func(string) error { return errors.New("sync failed") })
		auth, err := s.Prepare(classified("tool-1"), testTime)
		if err == nil || auth.Decision != gate.Deny {
			t.Fatalf("failed state write = %+v, %v", auth, err)
		}
	})
	t.Run("weak file", func(t *testing.T) {
		s := newTestStore(t)
		if _, err := s.Prepare(classified("tool-1"), testTime); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(s.root.Base(), statePath)
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		auth, err := s.Prepare(classified("tool-1"), testTime)
		if err == nil || auth.Decision != gate.Deny {
			t.Fatalf("weak state mode = %+v, %v", auth, err)
		}
	})
}

func TestAuditIsBoundedAndOmitsToolInput(t *testing.T) {
	s := newTestStore(t)
	call := classified("tool-1")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	if err := s.Finish(first.RequestID, call.ToolCallID, true, testTime.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	state, err := load(s.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Attempts) != 1 {
		t.Fatalf("attempts = %d, want one", len(state.Attempts))
	}
	a := state.Attempts[0]
	if a.ID != first.AttemptID || a.Request != first.RequestID || a.Actor != "seat" || a.HarnessSession != "session-1" ||
		a.Decision != "allow" || a.Outcome != "spent" || a.Channel != "buzz" || a.Finished == nil {
		t.Fatalf("audit = %+v", a)
	}
	data, err := os.ReadFile(filepath.Join(s.root.Base(), statePath))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"do-not-store-this-secret", "gh pr merge 42", "fixture-public-key"} {
		if strings.Contains(string(data), forbidden) {
			t.Fatalf("state retained %q: %s", forbidden, data)
		}
	}
	if a.BaseRoot != s.scope.BaseRoot || a.QueueSession != s.scope.QueueSession {
		t.Fatalf("audit lost its queue scope: %+v", a)
	}
	if info, err := os.Stat(filepath.Join(s.root.Base(), statePath)); err != nil || info.Mode().Perm() != 0o600 || info.Size() > maxStateSize {
		t.Fatalf("state file = %+v, %v", info, err)
	}
}

// Review found that the write fence denied classified actions even on an open slot.
func TestRegisteredSlotPrepare(t *testing.T) {
	s := newTestStore(t)
	base := s.root.Base()
	if err := fsq.EnsureRootDirs(base); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "meta", "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.SlotAdd(base, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	result, err := s.Prepare(classified("tool-1"), testTime)
	if err != nil || result.Decision != gate.Ask {
		t.Fatalf("expected approval request, got %v: %v", result.Decision, err)
	}
}
