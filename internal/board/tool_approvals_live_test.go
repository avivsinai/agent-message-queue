package board

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

const toolFixtureHiddenInput = "this-raw-description-must-not-enter-the-board"

func openToolApprovalStore(t *testing.T) *actiongate.Store {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	return openScopedToolApprovalStore(t, "")
}

func openScopedToolApprovalStore(t *testing.T, session string) *actiongate.Store {
	t.Helper()
	base := t.TempDir()
	directory := base
	if session != "" {
		directory = filepath.Join(base, session)
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	identity, err := fsq.SnapshotDeliveryRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(directory, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	scope, err := actiongate.QueueRootScope(base, session)
	if err != nil {
		t.Fatal(err)
	}
	return actiongate.NewStore(root, scope)
}

func prepareToolApproval(t *testing.T, store *actiongate.Store, number int, at time.Time) (actiongate.Authorization, actiongate.Call) {
	t.Helper()
	work := "/tool-fixture/worktree"
	facts := gate.Facts{
		Session: fmt.Sprintf("session-%d", number), Harness: "claude", ToolName: "Bash",
		ToolInput: json.RawMessage(fmt.Sprintf(`{"command":"gh pr merge %d","description":"%s"}`, number, toolFixtureHiddenInput)),
		Cwd:       work, OwnerChannel: "terminal",
		Repository: gate.Repository{Worktree: work, CurrentBranch: "feature/example", Remotes: map[string]string{"origin": "https://example.invalid/owner/repo.git"}, DefaultBranches: map[string]string{"origin": "main"}, TagsComplete: true},
	}
	policy := gate.Policy{Enabled: true}
	result, _ := gate.Decide(policy, facts)
	call := actiongate.Call{Actor: "worker", Policy: policy, Facts: facts, Match: result, ToolCallID: fmt.Sprintf("call-%d", number), PermissionMode: "default"}
	auth, err := store.Prepare(call, at)
	if err != nil || auth.Decision != gate.Ask || auth.RequestID == "" {
		t.Fatalf("request preparation = %+v, %v", auth, err)
	}
	return auth, call
}

func resolveToolApproval(t *testing.T, store *actiongate.Store, auth actiongate.Authorization, call actiongate.Call, approved bool, at time.Time) {
	t.Helper()
	name := "tool-approval-" + call.ToolCallID
	dir, err := dialog.DirFor(name)
	if err != nil {
		t.Fatal(err)
	}
	request := dialog.Request{ID: dialog.NewID(), Harness: call.Facts.Harness, Session: call.Facts.Session, Tool: call.Facts.ToolName,
		ApprovalRequest: auth.RequestID, ToolCallID: call.ToolCallID,
		Text: "Review exact tool input", OpenedAt: at, PID: os.Getpid(), Options: []dialog.Option{{N: 1, Value: "allow", Label: "Allow once", Scope: dialog.ScopeOnce}, {N: 2, Value: "deny", Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
	if err := dialog.Open(dir, request); err != nil {
		t.Fatal(err)
	}
	if err := store.BindDialog(auth.RequestID, call.ToolCallID, name, request, call.Facts.ToolInput, at); err != nil {
		t.Fatal(err)
	}
	bound, err := store.View(auth.RequestID, at)
	if err != nil || bound.DialogBinding != name || bound.DialogID != request.ID {
		t.Fatalf("fixture binding = %+v, %v, want %s/%s", bound, err, name, request.ID)
	}
	want, evidenceBy := gate.Deny, dialog.ByBoard
	var got actiongate.Authorization
	if approved {
		want, evidenceBy = gate.Allow, dialog.ByBuzz
		if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
			t.Fatal(err)
		}
		evidence := dialog.Resolved{ID: request.ID, Outcome: dialog.OutcomeAllowed, Label: "Allow once", By: dialog.ByBuzz, At: at.Add(time.Second)}
		if _, err := dialog.RecordOwnerDecision(dir, evidence); err != nil {
			t.Fatal(err)
		}
		if _, err := dialog.Resolve(dir, evidence); err != nil {
			t.Fatal(err)
		}
		got, err = store.ResolveOwner(auth.RequestID, call.ToolCallID, at.Add(2*time.Second))
	} else {
		receipt := fmt.Sprintf("board-%08x-%012x", at.Unix()/60, 1234)
		got, err = store.RecordBoardDenial(auth.RequestID, call.ToolCallID, receipt, bound.ToolDigest, at.Add(time.Second))
	}
	if err != nil || got.Decision != want {
		t.Fatalf("fixture owner resolution = %+v, %v", got, err)
	}
	_, _, _, resolved, err := dialog.Lookup(dir, request.ID)
	if err != nil || resolved == nil || resolved.By != evidenceBy {
		t.Fatalf("fixture owner evidence = %+v, %v", resolved, err)
	}
}

func allToolApprovalStates(t *testing.T) ([]actiongate.Request, time.Time) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	requests := make([]actiongate.Request, 0, 5)
	for _, state := range []string{"pending", "approved", "denied", "expired", "spent"} {
		store := openToolApprovalStore(t)
		switch state {
		case "pending":
			prepareToolApproval(t, store, 1, now.Add(-10*time.Minute))
		case "expired":
			prepareToolApproval(t, store, 4, now.Add(-3*time.Hour))
		case "approved", "denied", "spent":
			at := now.Add(-10 * time.Minute)
			auth, call := prepareToolApproval(t, store, 2, at)
			resolveToolApproval(t, store, auth, call, state != "denied", at)
			if state == "spent" {
				if err := store.Finish(auth.RequestID, call.ToolCallID, true, at.Add(5*time.Second)); err != nil {
					t.Fatal(err)
				}
			}
		}
		records, err := store.List(now)
		if err != nil || len(records) != 1 {
			t.Fatalf("%s store list = %d records, %v", state, len(records), err)
		}
		if string(records[0].Status) != state {
			t.Fatalf("%s fixture = %s", state, records[0].Status)
		}
		requests = append(requests, records...)
	}
	return requests, now
}

func TestRealStoreListFeedsAllStatesToEveryBoardFace(t *testing.T) {
	records, now := allToolApprovalStates(t)
	set := readToolApprovals(func(time.Time) ([]ToolApproval, error) {
		return toolApprovalsFromState(records), nil
	}, now)
	if set.State != "ready" || len(set.Records) != 5 {
		t.Fatalf("state = %q, records = %d", set.State, len(set.Records))
	}
	expected := map[string]bool{"pending": true, "denied": true, "approved": true, "spent": true, "expired": true}
	for _, got := range set.Records {
		expected[got.Status] = false
	}
	for status, missing := range expected {
		if missing {
			t.Errorf("missing real %s record", status)
		}
	}
	// The approved attempt is active within its TTL. Board projection must
	// not spend it or derive a different state from the board clock.
	for _, record := range set.Records {
		if record.Status == "approved" && !record.ExpiresAt.After(now) {
			t.Fatal("approved fixture is already outside its TTL")
		}
	}
	model := Model{Config: DefaultConfig(), GeneratedAt: now, ConfirmedAt: now, PublishedAt: now, Version: "fixture"}
	attachToolApprovals(&model, set)
	if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].toolApprovalID != set.Records[0].ID {
		t.Fatalf("inbox approvals = %#v", model.Inbox.Items)
	}
	var page bytes.Buffer
	if err := writeLiveHTML(&page, model, "fixture-write-token", ""); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	writeRequests(&text, model, now)
	machine, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"Pending", "Approved", "Denied", "Expired", "Spent"} {
		if !strings.Contains(page.String(), ">"+status+"<") || !strings.Contains(text.String(), status) {
			t.Errorf("state %s missing from HTML or text", status)
		}
	}
	for _, face := range []string{page.String(), text.String(), string(machine)} {
		if strings.Contains(face, toolFixtureHiddenInput) || strings.Contains(face, "call-5") {
			t.Fatal("raw input or private tool binding reached a board face")
		}
	}
}
