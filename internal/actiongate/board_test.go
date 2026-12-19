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

func TestBoardDenialSameCommandRetry(t *testing.T) {
	// Review finding: a same-command retry must keep the original denial evidence.
	store, call, id, _ := pendingBoardRequest(t, false)
	first, err := store.View(id, testTime)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordBoardDenial(id, call.ToolCallID, "board-denial-receipt", first.ToolDigest, testTime.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	secondCall := call
	secondCall.ToolCallID = "tool-2"
	second, err := store.Prepare(secondCall, testTime.Add(3*time.Second))
	if err != nil || second.Decision != gate.Ask {
		t.Fatalf("second request = %+v, %v", second, err)
	}
	boardDialog(t, store, secondCall, second.RequestID, false)
	secondView, err := store.View(second.RequestID, testTime.Add(3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	// A fresh request for the same command must accept the owner's repeated denial.
	if _, err := store.RecordBoardDenial(second.RequestID, secondCall.ToolCallID, "board-denial-receipt", secondView.ToolDigest, testTime.Add(4*time.Second)); err != nil {
		t.Fatalf("repeated denial: %v", err)
	}
	resolved, err := store.View(second.RequestID, testTime.Add(4*time.Second))
	if err != nil || resolved.Status != Denied {
		t.Fatalf("repeated denial state = %+v, %v", resolved, err)
	}
}

func TestBoardDenialValidatesExistingAnswerBeforeWriting(t *testing.T) {
	t.Run("forged answer fields", func(t *testing.T) {
		for name, mutate := range map[string]func(map[string]any){
			"id":              func(fields map[string]any) { fields["id"] = "d-" + strings.Repeat("0", 32) },
			"by":              func(fields map[string]any) { fields["by"] = dialog.ByBuzz },
			"option":          func(fields map[string]any) { fields["option"] = 1 },
			"document_digest": func(fields map[string]any) { fields["document_digest"] = strings.Repeat("0", 64) },
			"credential":      func(fields map[string]any) { fields["credential"] = "other-receipt" },
			"event":           func(fields map[string]any) { fields["event"] = strings.Repeat("0", 64) },
			"text":            func(fields map[string]any) { fields["text"] = "forged owner text" },
			"signed_event":    func(fields map[string]any) { fields["signed_event"] = map[string]any{"id": "signed"} },
			"received_at":     func(fields map[string]any) { fields["received_at"] = testTime.Format(time.RFC3339Nano) },
			"agent":           func(fields map[string]any) { fields["agent"] = "agent" },
			"channel":         func(fields map[string]any) { fields["channel"] = "buzz" },
			"post_event":      func(fields map[string]any) { fields["post_event"] = "post" },
		} {
			t.Run(name, func(t *testing.T) {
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
				path := filepath.Join(dir, "answers", view.DialogID+".json")
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]any
				if err := json.Unmarshal(raw, &fields); err != nil {
					t.Fatal(err)
				}
				mutate(fields)
				raw, err = json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
				auth, err := store.RecordBoardDenial(id, call.ToolCallID, receipt, verified, testTime.Add(3*time.Second))
				if !errors.Is(err, ErrBoardDecisionConflict) || auth.Decision != gate.Deny {
					t.Fatalf("forged answer = %+v, %v", auth, err)
				}
				private, found, err := dialog.ReadOwnerDecision(dir, view.DialogID)
				if err != nil || found {
					t.Fatalf("forged answer gained private proof: %+v, %v", private, err)
				}
				_, _, _, visible, err := dialog.Lookup(dir, view.DialogID)
				if err != nil || visible != nil {
					t.Fatalf("forged answer gained visible proof: %+v, %v", visible, err)
				}
			})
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
	t.Run("denied external without answer stays read-only", func(t *testing.T) {
		store, call, id, dir := pendingExternalBoardRequest(t)
		if err := store.DenyTool(id, call.ToolCallID, "already denied", testTime.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		rootBefore := actionGateTreeDigest(t, store.root.Base())
		dialogBefore := actionGateTreeDigest(t, dir)
		auth, err := store.RecordBoardDenial(id, call.ToolCallID, "late-board-denial", boardToolDigest(t, store, id, testTime), testTime.Add(2*time.Second))
		if !errors.Is(err, ErrBoardDecisionConflict) || errors.Is(err, ErrBoardDenialConflict) || auth.Decision != gate.Deny {
			t.Fatalf("late denial without answer = %+v, %v", auth, err)
		}
		if rootAfter := actionGateTreeDigest(t, store.root.Base()); rootAfter != rootBefore {
			t.Fatal("late denial changed the approval tree")
		}
		if dialogAfter := actionGateTreeDigest(t, dir); dialogAfter != dialogBefore {
			t.Fatal("late denial changed the dialog and private store tree")
		}
	})
}
