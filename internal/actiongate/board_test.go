package actiongate

import (
	"errors"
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

func TestBoardDenialValidatesExistingAnswerBeforeWriting(t *testing.T) {
	t.Run("conflicting owner answer", func(t *testing.T) {
		store, call, id, dir := pendingBoardRequest(t, false)
		view, err := store.View(id, testTime)
		if err != nil {
			t.Fatal(err)
		}
		original := dialog.Answer{ID: view.DialogID, Option: 1, By: dialog.ByBuzz, At: testTime.Add(2 * time.Second)}
		if _, err := dialog.WriteAnswer(dir, original); err != nil {
			t.Fatal(err)
		}
		auth, err := store.RecordBoardDenial(id, call.ToolCallID, "board-answer-conflict", boardToolDigest(t, store, id, testTime), testTime.Add(3*time.Second))
		if !errors.Is(err, ErrBoardDecisionConflict) || auth.Decision != gate.Deny {
			t.Fatalf("conflicting answer = %+v, %v", auth, err)
		}
		_, _, answer, visible, err := dialog.Lookup(dir, view.DialogID)
		if err != nil || answer == nil || answer.By != dialog.ByBuzz || visible != nil {
			t.Fatalf("owner answer was replaced: answer=%+v visible=%+v err=%v", answer, visible, err)
		}
		private, found, err := dialog.ReadOwnerDecision(dir, view.DialogID)
		if err != nil || found {
			t.Fatalf("conflicting answer gained private proof: %+v, %v", private, err)
		}
	})
	t.Run("exact board answer retry", func(t *testing.T) {
		store, call, id, dir := pendingBoardRequest(t, false)
		view, err := store.View(id, testTime)
		if err != nil {
			t.Fatal(err)
		}
		receipt, verified := "board-answer-retry", boardToolDigest(t, store, id, testTime)
		proof := boardProofDigest(view.DialogBinding, view.DialogID, id, call.ToolCallID, dialog.OutcomeDenied, receipt, verified)
		answer := dialog.Answer{ID: view.DialogID, Option: 3, By: dialog.ByBoard, At: testTime.Add(2 * time.Second), Credential: receipt, Event: verified, DocumentDigest: proof}
		if _, err := dialog.WriteAnswer(dir, answer); err != nil {
			t.Fatal(err)
		}
		if _, err := dialog.BindEvent(dir, verified, view.DialogID); err != nil {
			t.Fatal(err)
		}
		auth, err := store.RecordBoardDenial(id, call.ToolCallID, receipt, verified, testTime.Add(3*time.Second))
		if err != nil || auth.Decision != gate.Deny {
			t.Fatalf("exact answer retry = %+v, %v", auth, err)
		}
		_, _, _, visible, err := dialog.Lookup(dir, view.DialogID)
		if err != nil || visible == nil || visible.By != dialog.ByBoard || visible.Outcome != dialog.OutcomeDenied {
			t.Fatalf("exact answer retry did not publish once: %+v, %v", visible, err)
		}
	})
}
