package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func TestClaudeGateExternalApprovalStartsWithoutWaiting(t *testing.T) {
	fixture := newExternalGateProofFixture(t)
	home, cwd := fixture.home, fixture.cwd
	raw, err := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse", "session_id": "gate-external-session", "permission_mode": "bypassPermissions", "cwd": cwd,
		"tool_use_id": "toolu_external_1", "tool_name": "Bash", "tool_input": map[string]any{"command": externalTestMergeCommand},
	})
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	if code := claudeSubcommand([]string{"gate-hook"}, strings.NewReader(string(raw)), &stdout); code != 0 {
		t.Fatalf("pre-tool exit = %d", code)
	}
	var response struct {
		HookSpecificOutput struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		t.Fatalf("pre-tool output = %q: %v", stdout.String(), err)
	}
	if got := response.HookSpecificOutput.Decision; got != "deny" {
		t.Fatalf("first decision = %q, want deny", got)
	}
	if reason := response.HookSpecificOutput.Reason; !strings.Contains(reason, "after owner approval") || !strings.Contains(reason, "do not change it") {
		t.Fatalf("denial reason = %q", reason)
	}
	requests := gateRequests(t, home)
	if len(requests) != 1 {
		t.Fatalf("requests = %+v", requests)
	}
	request := requests[0]
	if request.Status != actiongate.Pending || request.RequestedChannel != "external" || request.ToolCallID != "toolu_external_1" {
		t.Fatalf("external request = %+v", request)
	}
	dir, err := dialog.DirRead("gate-external-e2e")
	if err != nil {
		t.Fatal(err)
	}
	dialogs, err := dialog.Requests(dir)
	if err != nil || len(dialogs) != 1 {
		t.Fatalf("dialogs = %+v, %v", dialogs, err)
	}
	opened := dialogs[0]
	if opened.PID != 0 {
		t.Fatalf("external dialog retains exited hook PID %d", opened.PID)
	}
	wantCommand := "allow " + request.ID + " " + opened.ID + " once"
	if !strings.Contains(opened.Text, wantCommand) {
		t.Fatalf("dialog text = %q, want %q", opened.Text, wantCommand)
	}
	if !strings.Contains(opened.Text, "PR #42 (github.com/example/project) head: 0123456789abcdef0123456789abcdef01234567") {
		t.Fatalf("external dialog does not name the PR head: %q", opened.Text)
	}
	if request.DialogID != opened.ID || request.DialogBinding != "gate-external-e2e" {
		t.Fatalf("request dialog binding = %+v", request)
	}
	if !opened.ExpiresAt.Equal(request.ExpiresAt) {
		t.Fatalf("dialog deadline %s differs from request deadline %s", opened.ExpiresAt, request.ExpiresAt)
	}
	if time.Until(opened.ExpiresAt) <= 0 {
		t.Fatalf("external dialog is already expired: %s", opened.ExpiresAt)
	}
}
