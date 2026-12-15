package claude

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func gateCallPayload(cwd, callID, event, command string) string {
	raw := gatePayload(cwd, command)
	raw = strings.Replace(raw, `"hook_event_name":"PreToolUse"`, `"hook_event_name":`+mustJSON(event), 1)
	return strings.Replace(raw, "toolu_fixture", callID, 1)
}

func runGateCall(t *testing.T, home, cwd, callID, event, command, want string) string {
	t.Helper()
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gateCallPayload(cwd, callID, event, command)), &output); code != 0 {
		t.Fatalf("%s exit = %d", event, code)
	}
	if event != gateHookType && output.Len() != 0 {
		t.Fatalf("%s printed a permission decision: %q", event, output.String())
	}
	if event != gateHookType && want == "" {
		return output.String()
	}
	_, decision, _ := gateResponse(t, output.String())
	if decision != want {
		t.Fatalf("%s output = %q, want %s", event, output.String(), want)
	}
	return output.String()
}

func TestGateTranscriptErrorDoesNotReleaseApprovedExecution(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	wait := runHook(t, input)
	request := openRequest(t, dir)
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	if decision := decisionOf(t, wait()); decision["behavior"] != "allow" {
		t.Fatalf("owner approval = %v", decision)
	}
	before := pendingGateRequests(t, home)
	if len(before) != 1 || before[0].Status != actiongate.Approved || before[0].ActiveAttempt == "" {
		t.Fatalf("approved execution = %+v", before)
	}
	scope, err := openGateScope(home, "fixture-session")
	if err != nil {
		t.Fatal(err)
	}
	defer scope.Close()
	identity := actiongate.ToolIdentity{Actor: scope.actor, Session: "fixture-session", Harness: harnessClaude,
		ToolName: "Bash", ToolCallID: "toolu_fixture", Input: testMergeInput()}
	if err := completeHarnessTool(scope.Store(), identity, false, false, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	after := pendingGateRequests(t, home)
	if len(after) != 1 || after[0].Status != actiongate.Approved || after[0].ActiveAttempt != before[0].ActiveAttempt {
		t.Fatalf("transcript error released execution: before=%+v after=%+v", before, after)
	}
}

func TestGatePendingTranscriptErrorDoesNotCreateRetryApproval(t *testing.T) {
	cwd := t.TempDir()
	home, _, _, _ := approvalFixture(t, cwd, "gh pr merge 42")
	scope, err := openGateScope(home, "fixture-session")
	if err != nil {
		t.Fatal(err)
	}
	defer scope.Close()
	identity := actiongate.ToolIdentity{Actor: scope.actor, Session: "fixture-session", Harness: harnessClaude,
		ToolName: "Bash", ToolCallID: "toolu_fixture", Input: testMergeInput()}
	if err := completeHarnessTool(scope.Store(), identity, false, false, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	retry := strings.Replace(gatePayload(cwd, "gh pr merge 42"), "toolu_fixture", "toolu_retry", 1)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(retry), &output); code != 0 {
		t.Fatalf("retry exit = %d", code)
	}
	if _, decision, _ := gateResponse(t, output.String()); decision == "allow" {
		t.Fatalf("pending transcript error became reusable approval: %q", output.String())
	}
}

func TestGatePostToolUseSpendsOnlyTheExactCall(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	runGateCall(t, home, cwd, "toolu_fixture", gateHookType, "gh pr merge 42", "ask")
	for _, test := range []struct{ callID, event, command string }{
		{callID: "toolu_other", event: gatePostHookType, command: "gh pr merge 42"},
		{callID: "toolu_fixture", event: gatePostHookType, command: "git push origin HEAD"},
		{callID: "toolu_fixture", event: permissionHookType, command: "gh pr merge 42"},
	} {
		runGateCall(t, home, cwd, test.callID, test.event, test.command, "")
		requests := pendingGateRequests(t, home)
		if len(requests) != 1 || requests[0].Status != actiongate.Pending {
			t.Fatalf("unrelated completion changed the reservation: %+v", requests)
		}
	}
	for range 2 {
		runGateCall(t, home, cwd, "toolu_fixture", gatePostHookType, "gh pr merge 42", "")
		requests := pendingGateRequests(t, home)
		if len(requests) != 1 || requests[0].Status != actiongate.Spent || requests[0].ActiveAttempt != "" || requests[0].EvidenceChannel != "terminal" {
			t.Fatalf("exact success was not spent once: %+v", requests)
		}
	}
	runGateCall(t, home, cwd, "toolu_next", gateHookType, "gh pr merge 42", "ask")
}

func TestGateStartedFailureAllowsThreeExecutionsPerApproval(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	var requestID, previousAttempt string
	for execution := 1; execution <= 3; execution++ {
		callID := fmt.Sprintf("toolu_%d", execution)
		want := "allow"
		if execution == 1 {
			want = "ask"
		}
		runGateCall(t, home, cwd, callID, gateHookType, "gh pr merge 42", want)
		runGateCall(t, home, cwd, callID, gateFailureHookType, "gh pr merge 42", "")
		requests := pendingGateRequests(t, home)
		if len(requests) != 1 || requests[0].Status != actiongate.Approved || requests[0].ActiveAttempt != "" {
			t.Fatalf("started failure %d = %+v", execution, requests)
		}
		requestID = requests[0].ID
		if execution > 1 && requests[0].Attempt == previousAttempt {
			t.Fatalf("execution %d reused audit attempt %q", execution, previousAttempt)
		}
		previousAttempt = requests[0].Attempt
	}
	runGateCall(t, home, cwd, "toolu_4", gateHookType, "gh pr merge 42", "ask")
	records := gateDecisionsForTest(t, home)
	if len(records) != 4 {
		t.Fatalf("pre-tool decisions = %+v, want four without completion entries", records)
	}
	for i, want := range []string{"ask", "allow", "allow", "ask"} {
		if records[i]["decision"] != want {
			t.Fatalf("decision %d = %q, want %q", i+1, records[i]["decision"], want)
		}
	}
	requests := pendingGateRequests(t, home)
	if len(requests) != 2 {
		t.Fatalf("fourth execution did not create a fresh approval: %+v", requests)
	}
	for _, request := range requests {
		if request.ID == requestID && request.Status != actiongate.Approved {
			t.Fatalf("capped approval was reopened: %+v", requests)
		}
	}
}

func TestGateInterruptDoesNotReleaseExecution(t *testing.T) {
	runInterrupt := func(t *testing.T, home, cwd, callID string) {
		t.Helper()
		payload := strings.Replace(gateCallPayload(cwd, callID, gateFailureHookType, "gh pr merge 42"),
			`"tool_input":`, `"is_interrupt":true,"tool_input":`, 1)
		var output bytes.Buffer
		if code := RunGateHook(home, strings.NewReader(payload), &output); code != 0 || output.Len() != 0 {
			t.Fatalf("interrupt exit = %d, output = %q", code, output.String())
		}
	}

	t.Run("pending", func(t *testing.T) {
		home, cwd := t.TempDir(), t.TempDir()
		enableGateForTest(t, home)
		runGateCall(t, home, cwd, "toolu_pending", gateHookType, "gh pr merge 42", "ask")
		runInterrupt(t, home, cwd, "toolu_pending")
		requests := pendingGateRequests(t, home)
		if len(requests) != 1 || requests[0].Status != actiongate.Denied {
			t.Fatalf("pending interrupt created a retry: %+v", requests)
		}
		runGateCall(t, home, cwd, "toolu_pending_retry", gateHookType, "gh pr merge 42", "ask")
	})

	t.Run("approved", func(t *testing.T) {
		home, cwd := t.TempDir(), t.TempDir()
		enableGateForTest(t, home)
		runGateCall(t, home, cwd, "toolu_first", gateHookType, "gh pr merge 42", "ask")
		runGateCall(t, home, cwd, "toolu_first", gateFailureHookType, "gh pr merge 42", "")
		runGateCall(t, home, cwd, "toolu_approved", gateHookType, "gh pr merge 42", "allow")
		runInterrupt(t, home, cwd, "toolu_approved")
		requests := pendingGateRequests(t, home)
		if len(requests) != 1 || requests[0].Status != actiongate.Expired {
			t.Fatalf("approved interrupt created a retry: %+v", requests)
		}
		runGateCall(t, home, cwd, "toolu_approved_retry", gateHookType, "gh pr merge 42", "ask")
	})
}

func TestGateCompletionSurvivesUnreadableQueuePolicy(t *testing.T) {
	repo, home := setupSharedCheckoutApproval(t)
	config := filepath.Join(os.Getenv("AM_ROOT"), "meta", "config.json")
	good, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	runGateCall(t, home, repo, "toolu_fixture", gateHookType, "git restore .", "ask")
	if err := os.WriteFile(config, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGateCall(t, home, repo, "toolu_fixture", gatePostHookType, "git restore .", "")
	if err := os.WriteFile(config, good, 0o600); err != nil {
		t.Fatal(err)
	}
	requests := pendingGateRequests(t, home)
	if len(requests) != 1 || requests[0].Status != actiongate.Spent {
		t.Fatalf("unreadable queue policy orphaned the completed call: %+v", requests)
	}
}

func TestGateCompletionSurvivesPolicyDisabledAfterReservation(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	runGateCall(t, home, cwd, "toolu_fixture", gateHookType, "gh pr merge 42", "ask")
	if err := os.WriteFile(filepath.Join(home, ".amq", "one-way-actions.json"), []byte("{\"enabled\":false}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGateCall(t, home, cwd, "toolu_fixture", gatePostHookType, "gh pr merge 42", "")
	requests := pendingGateRequests(t, home)
	if len(requests) != 1 || requests[0].Status != actiongate.Spent {
		t.Fatalf("policy edit orphaned the completed call: %+v", requests)
	}
}
