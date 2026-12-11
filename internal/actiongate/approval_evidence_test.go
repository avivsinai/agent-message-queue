package actiongate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func failedBuzzApproval(t *testing.T) (*Store, Call, Authorization, string, string) {
	t.Helper()
	s := newTestStore(t)
	call := classified("evidence-approval")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor("test-binding")
	if err != nil {
		t.Fatal(err)
	}
	return s, call, first, dir, mustDialogID(t, s, first.RequestID)
}

func TestApprovalReuseRevalidatesOwnerEvidence(t *testing.T) {
	for _, test := range []struct {
		name   string
		alter  func(t *testing.T, dir, dialogID string)
		reason string
	}{
		{name: "deleted decision", alter: func(t *testing.T, dir, dialogID string) {
			if err := os.Remove(filepath.Join(dir, "resolved", dialogID+".json")); err != nil {
				t.Fatal(err)
			}
		}, reason: "could not be verified"},
		{name: "owner revoked approval", alter: func(t *testing.T, dir, dialogID string) {
			path := filepath.Join(dir, "resolved", dialogID+".json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var resolved map[string]any
			if err := json.Unmarshal(raw, &resolved); err != nil {
				t.Fatal(err)
			}
			resolved["outcome"] = dialog.OutcomeDenied
			resolved["label"] = "Deny"
			raw, err = json.Marshal(resolved)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}, reason: "revoked or denied"},
		{name: "altered dialog request", alter: func(t *testing.T, dir, dialogID string) {
			path := filepath.Join(dir, "requests", dialogID+".json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var request map[string]any
			if err := json.Unmarshal(raw, &request); err != nil {
				t.Fatal(err)
			}
			request["approval_request"] = "different-request"
			raw, err = json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}, reason: "does not match"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, _, _, dir, dialogID := failedBuzzApproval(t)
			test.alter(t, dir, dialogID)
			auth, err := s.Prepare(classified("evidence-retry"), testTime.Add(5*time.Second))
			if err != nil || auth.Decision != gate.Deny || auth.AttemptID == "" || !strings.Contains(auth.Reason, test.reason) {
				t.Fatalf("evidence reuse = %+v, %v", auth, err)
			}
		})
	}
}

func TestReadOwnerDecisionUsesEveryBindingParameter(t *testing.T) {
	s := newTestStore(t)
	call := classified("proof-parameters")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	dialogID := mustDialogID(t, s, first.RequestID)
	if proof, err := readOwnerDecision("test-binding", dialogID, first.RequestID, call.ToolCallID); err != nil || !proof.Approved {
		t.Fatalf("valid proof = %+v, %v", proof, err)
	}
	for _, test := range []struct {
		name       string
		binding    string
		dialog     string
		request    string
		toolCallID string
	}{
		{name: "binding", binding: "missing-binding", dialog: dialogID, request: first.RequestID, toolCallID: call.ToolCallID},
		{name: "dialog", binding: "test-binding", dialog: dialog.NewID(), request: first.RequestID, toolCallID: call.ToolCallID},
		{name: "request", binding: "test-binding", dialog: dialogID, request: "different-request", toolCallID: call.ToolCallID},
		{name: "tool call", binding: "test-binding", dialog: dialogID, request: first.RequestID, toolCallID: "different-call"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if proof, err := readOwnerDecision(test.binding, test.dialog, test.request, test.toolCallID); err == nil || proof.Approved {
				t.Fatalf("mismatched proof = %+v, %v", proof, err)
			}
		})
	}
}

func TestDialogCannotBindDifferentApprovalRequest(t *testing.T) {
	s := newTestStore(t)
	callA := classified("dialog-request-a")
	firstA, err := s.Prepare(callA, testTime)
	if err != nil {
		t.Fatal(err)
	}
	dir := openDialog(t, s, callA, firstA.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
	_, reqA, _, _, err := dialog.Lookup(dir, mustDialogID(t, s, firstA.RequestID))
	if err != nil {
		t.Fatal(err)
	}
	callB := classified("dialog-request-b")
	callB.Facts.ToolInput = []byte(`{"command":"gh pr merge 43"}`)
	firstB, err := s.Prepare(callB, testTime.Add(2*time.Second))
	if err != nil || firstB.RequestID == firstA.RequestID {
		t.Fatalf("second request = %+v, %v", firstB, err)
	}
	if err := s.BindDialog(firstB.RequestID, callB.ToolCallID, "test-binding", reqA, callB.Facts.ToolInput, testTime.Add(2*time.Second)); err == nil {
		t.Fatal("request A dialog bound to request B")
	}
}
