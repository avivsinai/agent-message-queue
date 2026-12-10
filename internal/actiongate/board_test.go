package actiongate

import (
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

func TestBoardOwnerRecordsExactOnceDecisionAndReplay(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, true)
	receipt, verified := "board-action-1", strings.Repeat("a", 64)
	auth, err := store.RecordBoardOwner(id, call.ToolCallID, true, receipt, verified, testTime.Add(3*time.Second))
	if err != nil || auth.Decision != gate.Allow {
		t.Fatalf("board approval = %+v, %v", auth, err)
	}
	_, _, answer, resolved, err := dialog.Lookup(dir, mustDialogID(t, store, id))
	if err != nil || resolved.By != dialog.ByBoard || answer.Option != 1 || answer.Event != verified {
		t.Fatalf("board dialog = %+v, %+v, %v", answer, resolved, err)
	}
	again, err := store.RecordBoardOwner(id, call.ToolCallID, true, receipt, verified, testTime.Add(4*time.Second))
	if err != nil || again.AttemptID != auth.AttemptID || again.Decision != gate.Allow {
		t.Fatalf("replayed approval = %+v, %v", again, err)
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
	if err := store.Finish(id, call.ToolCallID, true, testTime.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if result, err := store.RecordBoardOwner(id, call.ToolCallID, true, receipt, verified, testTime.Add(6*time.Second)); err == nil || result.Decision != gate.Deny {
		t.Fatalf("spent approval was reopened: %+v, %v", result, err)
	}
}

func TestBoardOwnerDenialStaysDenied(t *testing.T) {
	store, call, id, _ := pendingBoardRequest(t, false)
	result, err := store.RecordBoardOwner(id, call.ToolCallID, false, "board-denial", strings.Repeat("5", 64), testTime.Add(3*time.Second))
	if err != nil || result.Decision != gate.Deny {
		t.Fatalf("board denial = %+v, %v", result, err)
	}
	view, err := store.View(id, testTime.Add(3*time.Second))
	if err != nil || view.Status != Denied || view.EvidenceChannel != "board" || view.ActiveAttempt != "" {
		t.Fatalf("denied state = %+v, %v", view, err)
	}
}

func TestBoardOwnerPreservesFirstWriterAndRejectsClaims(t *testing.T) {
	t.Run("board wins", func(t *testing.T) {
		store, call, id, dir := pendingBoardRequest(t, false)
		if _, err := store.RecordBoardOwner(id, call.ToolCallID, true, "board-first", strings.Repeat("e", 64), testTime.Add(3*time.Second)); err != nil {
			t.Fatal(err)
		}
		view, err := store.View(id, testTime.Add(3*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		wrote, err := dialog.Resolve(dir, dialog.Resolved{ID: view.DialogID, Outcome: dialog.OutcomeAllowed, By: dialog.ByTerminal, At: testTime.Add(4 * time.Second)})
		if err != nil || wrote {
			t.Fatalf("late terminal resolution = %v, %v", wrote, err)
		}
		if view.EvidenceChannel != "board" {
			t.Fatalf("board evidence was displaced: %+v", view)
		}
	})
	t.Run("terminal outcome is not approval evidence", func(t *testing.T) {
		store, call, id, dir := pendingBoardRequest(t, false)
		resolveDialog(t, dir, mustDialogID(t, store, id), dialog.ByTerminal, true, testTime.Add(2*time.Second))
		result, err := store.RecordBoardOwner(id, call.ToolCallID, true, "board-action-2", strings.Repeat("b", 64), testTime.Add(3*time.Second))
		if err == nil || result.Decision != gate.Deny {
			t.Fatalf("late board decision = %+v, %v", result, err)
		}
		auth, err := store.ResolveOwner(id, call.ToolCallID, testTime.Add(4*time.Second))
		if err == nil || auth.Decision != gate.Deny {
			t.Fatalf("terminal outcome supplied approval: %+v, %v", auth, err)
		}
		view, err := store.View(id, testTime.Add(4*time.Second))
		if err != nil || view.Status != Pending || view.EvidenceChannel != "" {
			t.Fatalf("terminal outcome changed gate evidence: %+v, %v", view, err)
		}
	})
	t.Run("claim without proof", func(t *testing.T) {
		store, call, id, dir := pendingBoardRequest(t, false)
		resolveDialog(t, dir, mustDialogID(t, store, id), dialog.ByBoard, true, testTime.Add(2*time.Second))
		if result, err := store.ResolveOwner(id, call.ToolCallID, testTime.Add(3*time.Second)); err == nil || result.Decision != gate.Deny {
			t.Fatalf("bare board resolution = %+v, %v", result, err)
		}
		view, err := store.View(id, testTime.Add(3*time.Second))
		if err != nil || view.Status != Pending || view.DecidedAt != nil {
			t.Fatalf("bare board claim changed state: %+v, %v", view, err)
		}
	})
	t.Run("tool identity", func(t *testing.T) {
		store, _, id, _ := pendingBoardRequest(t, false)
		result, err := store.RecordBoardOwner(id, "other-tool", true, "board-action-3", strings.Repeat("c", 64), testTime.Add(3*time.Second))
		if err == nil || result.Decision != gate.Deny {
			t.Fatalf("mismatched tool call = %+v, %v", result, err)
		}
	})
}

func TestExpiredOwnerDecisionCannotReserveExecution(t *testing.T) {
	store, call, id, _ := pendingBoardRequest(t, false)
	view, err := store.View(id, testTime)
	if err != nil {
		t.Fatal(err)
	}
	late := view.ExpiresAt.Add(time.Second)
	if auth, err := store.ResolveOwner(id, call.ToolCallID, late); err == nil || auth.Decision == gate.Allow {
		t.Fatalf("late owner decision = %+v, %v", auth, err)
	}
	view, err = store.View(id, late)
	if err != nil || view.Status != Expired || view.ActiveAttempt != "" || view.EvidenceChannel != "" {
		t.Fatalf("late owner state = %+v, %v", view, err)
	}
}

func TestBoardOwnerRejectsTamperedEvidenceDigest(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, false)
	view, err := store.View(id, testTime)
	if err != nil {
		t.Fatal(err)
	}
	receipt, verified := "board-action-tampered", strings.Repeat("7", 64)
	answer := dialog.Answer{ID: view.DialogID, Option: 1, By: dialog.ByBoard, At: testTime.Add(2 * time.Second), Credential: receipt, Event: verified}
	answer.DocumentDigest = boardProofDigest(view.DialogBinding, view.DialogID, id, call.ToolCallID, dialog.OutcomeAllowed, receipt, verified)
	replacement := "0"
	if strings.HasPrefix(answer.DocumentDigest, "0") {
		replacement = "1"
	}
	answer.DocumentDigest = replacement + answer.DocumentDigest[1:]
	if _, err := dialog.WriteAnswer(dir, answer); err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.Resolve(dir, dialog.Resolved{ID: view.DialogID, Outcome: dialog.OutcomeAllowed, Label: "Allow once", By: dialog.ByBoard, At: answer.At}); err != nil {
		t.Fatal(err)
	}
	if auth, err := store.ResolveOwner(id, call.ToolCallID, testTime.Add(3*time.Second)); err == nil || auth.Decision == gate.Allow {
		t.Fatalf("tampered board evidence = %+v, %v", auth, err)
	}
	view, err = store.View(id, testTime.Add(3*time.Second))
	if err != nil || view.Status != Pending || view.DecidedAt != nil || view.EvidenceChannel != "" {
		t.Fatalf("tampered board evidence changed state: %+v, %v", view, err)
	}
}

func TestBoardOwnerRejectsBroaderScopeEvidence(t *testing.T) {
	store, call, id, dir := pendingBoardRequest(t, true)
	view, err := store.View(id, testTime)
	if err != nil {
		t.Fatal(err)
	}
	verified, receipt := strings.Repeat("d", 64), "board-action-4"
	answer := dialog.Answer{ID: view.DialogID, Option: 2, By: dialog.ByBoard, At: testTime.Add(2 * time.Second), Credential: receipt, Event: verified}
	answer.DocumentDigest = boardProofDigest(view.DialogBinding, view.DialogID, id, call.ToolCallID, dialog.OutcomeAllowed, receipt, verified)
	if _, err := dialog.WriteAnswer(dir, answer); err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.Resolve(dir, dialog.Resolved{ID: view.DialogID, Outcome: dialog.OutcomeAllowed, Label: "Allow this session", By: dialog.ByBoard, At: answer.At}); err != nil {
		t.Fatal(err)
	}
	result, err := store.ResolveOwner(id, call.ToolCallID, testTime.Add(3*time.Second))
	if err == nil || result.Decision != gate.Deny {
		t.Fatalf("broadened board evidence = %+v, %v", result, err)
	}
}

func mustDialogID(t *testing.T, store *Store, id string) string {
	t.Helper()
	view, err := store.View(id, testTime)
	if err != nil {
		t.Fatal(err)
	}
	return view.DialogID
}
