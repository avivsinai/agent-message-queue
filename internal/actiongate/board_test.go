package actiongate

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func boardDialog(t *testing.T, store *Store, call Call, requestID string, broad bool) string {
	t.Helper()
	dir, err := dialog.DirFor("test-binding")
	if err != nil {
		t.Fatal(err)
	}
	at := testTime.Add(time.Second)
	options := []dialog.Option{
		{N: 1, Value: "allow", Label: "Allow once", Scope: dialog.ScopeOnce},
		{N: 3, Value: "deny", Label: "Deny", Deny: true, Scope: dialog.ScopeOnce},
	}
	if broad {
		options = append(options, dialog.Option{N: 2, Value: "allow-session", Label: "Allow this session", Scope: dialog.ScopeSession})
	}
	req := dialog.Request{ID: dialog.NewID(), Harness: call.Facts.Harness, Session: call.Facts.Session, Tool: call.Facts.ToolName,
		Text: "Review exact tool input", OpenedAt: at, Options: options, Complete: true}
	view, err := store.View(requestID, at)
	if err != nil {
		t.Fatal(err)
	}
	req.ApprovalRequest = requestID
	req.ToolCallID = call.ToolCallID
	if view.RequestedChannel == "external" {
		req.ExpiresAt = view.ExpiresAt
		req.Text = dialog.ExternalCommandText(req, "$ gh pr merge 42")
	}
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	if err := store.BindDialog(requestID, call.ToolCallID, "test-binding", req, call.Facts.ToolInput, at); err != nil {
		t.Fatal(err)
	}
	return dir
}

func pendingBoardRequest(t *testing.T, broad bool) (*Store, Call, string, string) {
	t.Helper()
	store := newTestStore(t)
	call := classified("tool-1")
	auth, err := store.Prepare(call, testTime)
	if err != nil || auth.Decision != gate.Ask {
		t.Fatalf("prepare = %+v, %v", auth, err)
	}
	dir := boardDialog(t, store, call, auth.RequestID, broad)
	return store, call, auth.RequestID, dir
}

func boardToolDigest(t *testing.T, store *Store, id string, at time.Time) string {
	t.Helper()
	view, err := store.View(id, at)
	if err != nil {
		t.Fatal(err)
	}
	return view.ToolDigest
}

func TestBoardDenialRecordsPrivateProofAndExactReplay(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, true)
	receipt, verified := "board-action-1", boardToolDigest(t, store, id, testTime)
	auth, err := store.RecordBoardDenial(id, call.ToolCallID, receipt, verified, testTime.Add(3*time.Second))
	if err != nil || auth.Decision != gate.Deny {
		t.Fatalf("board denial = %+v, %v", auth, err)
	}
	dialogID := mustDialogID(t, store, id)
	_, _, answer, resolved, err := dialog.Lookup(dir, dialogID)
	if err != nil || resolved.By != dialog.ByBoard || resolved.Outcome != dialog.OutcomeDenied || answer.Option != 3 || answer.Event != verified {
		t.Fatalf("board dialog = %+v, %+v, %v", answer, resolved, err)
	}
	private, found, err := dialog.ReadOwnerDecision(dir, dialogID)
	if err != nil || !found || private.By != dialog.ByBoard || private.Outcome != dialog.OutcomeDenied {
		t.Fatalf("private board proof = %+v, found=%t, %v", private, found, err)
	}
	again, err := store.RecordBoardDenial(id, call.ToolCallID, receipt, verified, testTime.Add(4*time.Second))
	if err != nil || again.AttemptID != auth.AttemptID || again.Decision != gate.Deny {
		t.Fatalf("replayed denial = %+v, %v", again, err)
	}
	attempts := 0
	if err := store.transaction(testTime.Add(4*time.Second), func(state *State) error {
		attempts = len(state.Attempts)
		return errReadOnly
	}); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Fatalf("replayed board decision added audit entries: %d", attempts)
	}
	conflict, err := store.RecordBoardDenial(id, call.ToolCallID, "board-action-other", verified, testTime.Add(5*time.Second))
	if !errors.Is(err, ErrBoardDecisionConflict) || conflict.Decision != gate.Deny {
		t.Fatalf("different board receipt was not a typed conflict: %+v, %v", conflict, err)
	}
}

func TestBoardDenialStaysDeniedAndKeepsFirstWriter(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, false)
	result, err := store.RecordBoardDenial(id, call.ToolCallID, "board-denial", boardToolDigest(t, store, id, testTime), testTime.Add(3*time.Second))
	if err != nil || result.Decision != gate.Deny {
		t.Fatalf("board denial = %+v, %v", result, err)
	}
	view, err := store.View(id, testTime.Add(3*time.Second))
	if err != nil || view.Status != Denied || view.EvidenceChannel != "board" || view.ActiveAttempt != "" {
		t.Fatalf("denied state = %+v, %v", view, err)
	}
	wrote, err := dialog.Resolve(dir, dialog.Resolved{ID: view.DialogID, Outcome: dialog.OutcomeAllowed, By: dialog.ByTerminal, At: testTime.Add(4 * time.Second)})
	if err != nil || wrote {
		t.Fatalf("late terminal resolution = %v, %v", wrote, err)
	}
}

func TestBoardDenialRejectsOtherOwnerEvidence(t *testing.T) {
	t.Run("terminal outcome", func(t *testing.T) {
		store, call, id, dir := pendingBoardRequest(t, false)
		resolveDialog(t, dir, mustDialogID(t, store, id), dialog.ByTerminal, true, testTime.Add(2*time.Second))
		result, err := store.RecordBoardDenial(id, call.ToolCallID, "board-action-2", boardToolDigest(t, store, id, testTime), testTime.Add(3*time.Second))
		if err == nil || result.Decision != gate.Deny {
			t.Fatalf("late board decision = %+v, %v", result, err)
		}
		view, err := store.View(id, testTime.Add(4*time.Second))
		if err != nil || view.Status != Pending || view.EvidenceChannel != "" {
			t.Fatalf("terminal outcome changed gate evidence: %+v, %v", view, err)
		}
	})
	t.Run("bare board claim", func(t *testing.T) {
		store, _, id, dir := pendingBoardRequest(t, false)
		resolveDialog(t, dir, mustDialogID(t, store, id), dialog.ByBoard, true, testTime.Add(2*time.Second))
		if result, err := store.ResolveOwner(id, "tool-1", testTime.Add(3*time.Second)); result.Decision != gate.Deny || result.Reason == "" {
			t.Fatalf("bare board resolution = %+v, %v", result, err)
		}
		view, err := store.View(id, testTime.Add(3*time.Second))
		if err != nil || view.Status != Denied || view.DecidedAt == nil || view.EvidenceChannel != "" || view.ActiveAttempt != "" {
			t.Fatalf("bare board claim did not fail closed: %+v, %v", view, err)
		}
	})
	t.Run("tool identity", func(t *testing.T) {
		store, _, id, _ := pendingBoardRequest(t, false)
		result, err := store.RecordBoardDenial(id, "other-tool", "board-action-3", boardToolDigest(t, store, id, testTime), testTime.Add(3*time.Second))
		if err == nil || result.Decision != gate.Deny {
			t.Fatalf("mismatched tool call = %+v, %v", result, err)
		}
	})
}

func TestBoardApprovalEvidenceCannotResolve(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, false)
	view, err := store.View(id, testTime)
	if err != nil {
		t.Fatal(err)
	}
	receipt, verified := "board-action-approval", boardToolDigest(t, store, id, testTime)
	answer := dialog.Answer{ID: view.DialogID, Option: 1, By: dialog.ByBoard, At: testTime.Add(2 * time.Second), Credential: receipt, Event: verified}
	answer.DocumentDigest = boardProofDigest(view.DialogBinding, view.DialogID, id, call.ToolCallID, dialog.OutcomeAllowed, receipt, verified)
	if _, err := dialog.WriteAnswer(dir, answer); err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.RecordOwnerDecision(dir, dialog.Resolved{ID: view.DialogID, Outcome: dialog.OutcomeAllowed, Label: "Allow once", By: dialog.ByBoard, At: answer.At}); err != nil {
		t.Fatal(err)
	}
	if auth, err := store.ResolveOwnerPrivate(id, call.ToolCallID, testTime.Add(3*time.Second)); auth.Decision != gate.Deny || auth.Reason == "" {
		t.Fatalf("board approval evidence resolved: %+v, %v", auth, err)
	}
	view, err = store.View(id, testTime.Add(3*time.Second))
	if err != nil || view.Status != Denied || view.DecidedAt == nil || view.EvidenceChannel != "" || view.ActiveAttempt != "" {
		t.Fatalf("board approval evidence did not fail closed: %+v, %v", view, err)
	}
}

func TestBoardDenialRejectsTamperedEvidenceDigest(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, false)
	view, err := store.View(id, testTime)
	if err != nil {
		t.Fatal(err)
	}
	receipt, verified := "board-action-tampered", boardToolDigest(t, store, id, testTime)
	answer := dialog.Answer{ID: view.DialogID, Option: 3, By: dialog.ByBoard, At: testTime.Add(2 * time.Second), Credential: receipt, Event: verified}
	answer.DocumentDigest = boardProofDigest(view.DialogBinding, view.DialogID, id, call.ToolCallID, dialog.OutcomeDenied, receipt, verified)
	replacement := "0"
	if strings.HasPrefix(answer.DocumentDigest, "0") {
		replacement = "1"
	}
	answer.DocumentDigest = replacement + answer.DocumentDigest[1:]
	if _, err := dialog.WriteAnswer(dir, answer); err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.RecordOwnerDecision(dir, dialog.Resolved{ID: view.DialogID, Outcome: dialog.OutcomeDenied, Label: "Deny", By: dialog.ByBoard, At: answer.At}); err != nil {
		t.Fatal(err)
	}
	if auth, err := store.ResolveOwnerPrivate(id, call.ToolCallID, testTime.Add(3*time.Second)); auth.Decision != gate.Deny || auth.Reason == "" {
		t.Fatalf("tampered board evidence = %+v, %v", auth, err)
	}
	view, err = store.View(id, testTime.Add(3*time.Second))
	if err != nil || view.Status != Pending || view.DecidedAt != nil || view.EvidenceChannel != "" {
		t.Fatalf("tampered board evidence changed state: %+v, %v", view, err)
	}
}

func TestBoardDecisionOnOldFormatDialogWritesNoEvidence(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, false)
	dialogID := mustDialogID(t, store, id)
	path := filepath.Join(dir, "requests", dialogID+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "tool_call_id")
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordBoardDenial(id, call.ToolCallID, "board-action-old", boardToolDigest(t, store, id, testTime), testTime.Add(3*time.Second)); err == nil {
		t.Fatal("old-format dialog accepted a board decision")
	}
	_, _, answer, resolved, err := dialog.Lookup(dir, dialogID)
	if err != nil || answer != nil || resolved != nil {
		t.Fatalf("refused dialog received evidence: answer=%+v resolved=%+v err=%v", answer, resolved, err)
	}
}

func TestBoardOwnerRejectsWrongToolDigest(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, false)
	verified := boardToolDigest(t, store, id, testTime)
	wrong := "b" + verified[1:]
	if wrong == verified {
		wrong = "a" + verified[1:]
	}
	if _, err := store.RecordBoardDenial(id, call.ToolCallID, "board-wrong-digest", wrong, testTime.Add(3*time.Second)); err == nil {
		t.Fatal("wrong authenticated digest was accepted")
	}
	_, _, answer, resolved, err := dialog.Lookup(dir, mustDialogID(t, store, id))
	if err != nil || answer != nil || resolved != nil {
		t.Fatalf("wrong digest received evidence: answer=%+v resolved=%+v err=%v", answer, resolved, err)
	}
}

func TestBoardDecisionWithMismatchedToolWritesNoEvidence(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, false)
	dialogID := mustDialogID(t, store, id)
	path := filepath.Join(dir, "requests", dialogID+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	fields["tool"] = "OtherTool"
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordBoardDenial(id, call.ToolCallID, "board-wrong-tool", boardToolDigest(t, store, id, testTime), testTime.Add(3*time.Second)); err == nil {
		t.Fatal("mismatched dialog tool was accepted")
	}
	_, _, answer, resolved, err := dialog.Lookup(dir, dialogID)
	if err != nil || answer != nil || resolved != nil {
		t.Fatalf("mismatched tool received evidence: answer=%+v resolved=%+v err=%v", answer, resolved, err)
	}
}
