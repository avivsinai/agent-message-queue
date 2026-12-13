package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func externalSignedStart(t *testing.T, f *externalGateProofFixture) (actiongate.Request, dialog.Request) {
	t.Helper()
	request, opened := f.start(t)
	f.answer(t, f.signedAnswer(t, request, opened, f.owner, dialog.ExternalCommand(opened), time.Now(), time.Now()))
	return request, opened
}

func externalAllow(t *testing.T, f *externalGateProofFixture, callID string) {
	t.Helper()
	if decision, reason := f.call(t, callID, "gh pr merge 42", "PreToolUse"); decision != "allow" {
		t.Fatalf("%s decision = %q, reason %q", callID, decision, reason)
	}
}

func externalDeny(t *testing.T, f *externalGateProofFixture, callID, command string) {
	t.Helper()
	if decision, _ := f.call(t, callID, command, "PreToolUse"); decision != "deny" {
		t.Fatalf("%s decision = %q, want deny", callID, decision)
	}
}

func externalInterrupt(t *testing.T, f *externalGateProofFixture, callID string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"hook_event_name": "PostToolUseFailure", "session_id": "gate-external-session", "permission_mode": "bypassPermissions", "cwd": f.cwd,
		"tool_use_id": callID, "tool_name": "Bash", "tool_input": map[string]any{"command": externalTestMergeCommand}, "is_interrupt": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	if code := claudeSubcommand([]string{"gate-hook"}, strings.NewReader(string(raw)), &stdout); code != 0 || stdout.Len() != 0 {
		t.Fatalf("interrupt exit = %d, output %q", code, stdout.String())
	}
}

func externalRequest(t *testing.T, f *externalGateProofFixture, id string) actiongate.Request {
	t.Helper()
	for _, request := range gateRequests(t, f.home) {
		if request.ID == id {
			return request
		}
	}
	t.Fatalf("request %s not found", id)
	return actiongate.Request{}
}

// TestClaudeGateExternalApprovalStateEventMatrix executes every external state
// edge in the approved design. Cryptographic refusal variants are in
// TestClaudeGateExternalApprovalRefusesInvalidEvidence.
func TestClaudeGateExternalApprovalStateEventMatrix(t *testing.T) {
	tests := []struct {
		name string
		run  func(*testing.T, *externalGateProofFixture)
	}{
		{name: "N first call to E", run: func(t *testing.T, f *externalGateProofFixture) {
			request, _ := f.start(t)
			if request.Status != actiongate.Pending || request.ActiveAttempt != "" {
				t.Fatalf("first request = %+v", request)
			}
		}},
		{name: "E unanswered retry stays E", run: func(t *testing.T, f *externalGateProofFixture) {
			request, _ := f.start(t)
			externalDeny(t, f, "toolu_external_2", "gh pr merge 42")
			if got := externalRequest(t, f, request.ID); got.Status != actiongate.Pending {
				t.Fatalf("unanswered request = %+v", got)
			}
		}},
		{name: "E different fingerprint stays E without dialog", run: func(t *testing.T, f *externalGateProofFixture) {
			request, _ := f.start(t)
			externalDeny(t, f, "toolu_external_2", "gh pr merge 43")
			if got := externalRequest(t, f, request.ID); got.Status != actiongate.Pending {
				t.Fatalf("original request = %+v", got)
			}
			if dialogs, err := dialog.Requests(f.dir); err != nil || len(dialogs) != 1 {
				t.Fatalf("dialogs = %+v, %v", dialogs, err)
			}
		}},
		{name: "E signed approval to A", run: func(t *testing.T, f *externalGateProofFixture) {
			request, _ := externalSignedStart(t, f)
			externalAllow(t, f, "toolu_external_2")
			if got := externalRequest(t, f, request.ID); got.Status != actiongate.Approved || got.ActiveAttempt == "" {
				t.Fatalf("approved request = %+v", got)
			}
		}},
		{name: "I exact retry to A", run: func(t *testing.T, f *externalGateProofFixture) {
			request, _ := externalSignedStart(t, f)
			externalAllow(t, f, "toolu_external_2")
			f.call(t, "toolu_external_2", "gh pr merge 42", "PostToolUseFailure")
			externalAllow(t, f, "toolu_external_3")
			if got := externalRequest(t, f, request.ID); got.Status != actiongate.Approved || got.ActiveAttempt == "" {
				t.Fatalf("idle retry = %+v", got)
			}
		}},
		{name: "E owner denial to D", run: func(t *testing.T, f *externalGateProofFixture) {
			request, opened := f.start(t)
			f.answer(t, dialog.Answer{ID: opened.ID, Option: 2, By: dialog.ByBoard, At: time.Now()})
			externalDeny(t, f, "toolu_external_2", "gh pr merge 42")
			if got := externalRequest(t, f, request.ID); got.Status != actiongate.Denied || got.ActiveAttempt != "" {
				t.Fatalf("denied request = %+v", got)
			}
		}},
		{name: "E board allow stays E", run: func(t *testing.T, f *externalGateProofFixture) {
			request, opened := f.start(t)
			f.answer(t, dialog.Answer{ID: opened.ID, Option: 1, By: dialog.ByBoard, At: time.Now()})
			externalDeny(t, f, "toolu_external_2", "gh pr merge 42")
			if got := externalRequest(t, f, request.ID); got.Status != actiongate.Pending || got.EvidenceChannel != "" {
				t.Fatalf("board approval = %+v", got)
			}
		}},
		{name: "E invalid proof stays E", run: func(t *testing.T, f *externalGateProofFixture) {
			request, opened := f.start(t)
			f.answer(t, dialog.Answer{ID: opened.ID, Option: 1, By: dialog.ByBuzz, At: time.Now()})
			externalDeny(t, f, "toolu_external_2", "gh pr merge 42")
			if got := externalRequest(t, f, request.ID); got.Status != actiongate.Pending || got.EvidenceChannel != "" {
				t.Fatalf("invalid proof = %+v", got)
			}
		}},
		{name: "A success to S", run: func(t *testing.T, f *externalGateProofFixture) {
			request, _ := externalSignedStart(t, f)
			externalAllow(t, f, "toolu_external_2")
			f.call(t, "toolu_external_2", "gh pr merge 42", "PostToolUse")
			if got := externalRequest(t, f, request.ID); got.Status != actiongate.Spent || got.ActiveAttempt != "" {
				t.Fatalf("spent request = %+v", got)
			}
		}},
		{name: "A failure to I", run: func(t *testing.T, f *externalGateProofFixture) {
			request, _ := externalSignedStart(t, f)
			externalAllow(t, f, "toolu_external_2")
			f.call(t, "toolu_external_2", "gh pr merge 42", "PostToolUseFailure")
			if got := externalRequest(t, f, request.ID); got.Status != actiongate.Approved || got.ActiveAttempt != "" {
				t.Fatalf("failed request = %+v", got)
			}
		}},
		{name: "A competing retry stays A", run: func(t *testing.T, f *externalGateProofFixture) {
			request, _ := externalSignedStart(t, f)
			externalAllow(t, f, "toolu_external_2")
			externalDeny(t, f, "toolu_external_3", "gh pr merge 42")
			if got := externalRequest(t, f, request.ID); got.Status != actiongate.Approved || got.ActiveAttempt == "" {
				t.Fatalf("competing request = %+v", got)
			}
		}},
		{name: "A interruption to X", run: func(t *testing.T, f *externalGateProofFixture) {
			request, _ := externalSignedStart(t, f)
			externalAllow(t, f, "toolu_external_2")
			externalInterrupt(t, f, "toolu_external_2")
			if got := externalRequest(t, f, request.ID); got.Status != actiongate.Expired || got.ActiveAttempt != "" {
				t.Fatalf("interrupted request = %+v", got)
			}
		}},
		{name: "E session end to X", run: func(t *testing.T, f *externalGateProofFixture) {
			request, _ := externalSignedStart(t, f)
			if _, _, err := binding.Detach(func(b binding.Binding) bool { return b.Name == "gate-external-e2e" }, nil); err != nil {
				t.Fatal(err)
			}
			externalDeny(t, f, "toolu_external_2", "gh pr merge 42")
			if got := externalRequest(t, f, request.ID); got.Status != actiongate.Expired {
				t.Fatalf("session-ended request = %+v", got)
			}
		}},
		{name: "E TTL to X", run: func(t *testing.T, f *externalGateProofFixture) {
			request, _ := externalSignedStart(t, f)
			requested := time.Now().UTC().Add(-2 * time.Second)
			expired := requested.Add(time.Second)
			editExternalState(t, f, func(state map[string]any) {
				for _, value := range state["requests"].(map[string]any) {
					request := value.(map[string]any)
					request["requested_at"] = requested.Format(time.RFC3339Nano)
					request["expires_at"] = expired.Format(time.RFC3339Nano)
				}
				for _, value := range state["attempts"].([]any) {
					attempt := value.(map[string]any)
					attempt["started_at"] = requested.Format(time.RFC3339Nano)
					attempt["expires_at"] = expired.Format(time.RFC3339Nano)
				}
			})
			externalDeny(t, f, "toolu_external_2", "gh pr merge 42")
			if got := externalRequest(t, f, request.ID); got.Status != actiongate.Expired {
				t.Fatalf("expired request = %+v", got)
			}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.run(t, newExternalGateProofFixture(t))
		})
	}
}
