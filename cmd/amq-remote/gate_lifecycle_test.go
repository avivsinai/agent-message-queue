package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func TestClaudeGateApproveOnceEndToEnd(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AM_ROOT", "")
	t.Setenv("AM_ME", "")
	for _, name := range []string{"AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(binding.EnvPath, "")
	if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "one-way-actions.json"), []byte("{\"enabled\":true}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := binding.WriteNamed(binding.Binding{Name: "gate-e2e", Carrier: binding.CarrierNative, Harness: "claude",
		Root: t.TempDir(), Target: "fixture-target", NativeSession: "gate-session", BoundAt: "2026-12-10T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor("gate-e2e")
	if err != nil {
		t.Fatal(err)
	}
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	call := func(callID, event string) string {
		raw, err := json.Marshal(map[string]any{
			"hook_event_name": event, "session_id": "gate-session", "permission_mode": "default", "cwd": cwd,
			"tool_use_id": callID, "tool_name": "Bash", "tool_input": map[string]any{"command": "gh pr merge 42"},
		})
		if err != nil {
			t.Fatal(err)
		}
		var stdout bytes.Buffer
		if code := claudeSubcommand([]string{"gate-hook"}, strings.NewReader(string(raw)), &stdout); code != 0 {
			t.Fatalf("%s exit = %d", event, code)
		}
		return stdout.String()
	}
	decision := func(callID string) string {
		out := call(callID, "PreToolUse")
		var response struct {
			HookSpecificOutput struct {
				Decision string `json:"permissionDecision"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal([]byte(out), &response); err != nil {
			t.Fatalf("pre-tool output = %q: %v", out, err)
		}
		return response.HookSpecificOutput.Decision
	}
	if got := decision("toolu_1"); got != "ask" {
		t.Fatalf("first decision = %q", got)
	}

	// PermissionRequest has no tool_use_id. Only the reservation's actor,
	// session, harness, and exact tool digest can bind this owner answer.
	permission, err := json.Marshal(map[string]any{
		"hook_event_name": "PermissionRequest", "session_id": "gate-session", "cwd": cwd,
		"transcript_path": filepath.Join(t.TempDir(), "session.jsonl"),
		"tool_name":       "Bash", "tool_input": map[string]any{"command": "gh pr merge 42"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var permissionOut, permissionErr bytes.Buffer
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStderr := os.Stderr
	os.Stderr = stderrWriter
	stderrDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(&permissionErr, stderrReader)
		close(stderrDone)
	}()
	ended := make(chan int, 1)
	go func() {
		code := claudeSubcommand([]string{"permission-hook"}, strings.NewReader(string(permission)), &permissionOut)
		_ = stderrWriter.Close()
		os.Stderr = oldStderr
		ended <- code
	}()
	stderrText := func(wait bool) string {
		if wait {
			<-stderrDone
		} else {
			select {
			case <-stderrDone:
			default:
				return "hook still running"
			}
		}
		return permissionErr.String()
	}
	var request dialog.Request
	for deadline := time.Now().Add(5 * time.Second); ; {
		select {
		case code := <-ended:
			t.Fatalf("permission hook ended before publishing: exit=%d stdout=%q stderr=%q", code, permissionOut.String(), stderrText(true))
		default:
		}
		requests, err := dialog.Requests(dir)
		if err == nil && len(requests) == 1 {
			request = requests[0]
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no permission dialog: %v; stdout=%q stderr=%q", err, permissionOut.String(), stderrText(false))
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	wait := 5 * time.Second
	if deadline, ok := t.Deadline(); ok {
		if remaining := time.Until(deadline) - time.Second; remaining > wait {
			wait = min(remaining, 30*time.Second)
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case code := <-ended:
		if code != 0 {
			t.Fatalf("permission exit = %d; stdout=%q stderr=%q", code, permissionOut.String(), stderrText(true))
		}
	case <-timer.C:
		open, requestErr := dialog.Requests(dir)
		_, _, recorded, resolved, stateErr := dialog.Lookup(dir, request.ID)
		t.Fatalf("permission hook did not end within %s after the Buzz answer; open=%d answer=%+v resolution=%+v requests_error=%v state_error=%v",
			wait, len(open), recorded, resolved, requestErr, stateErr)
	}
	var answer struct {
		HookSpecificOutput struct {
			Event    string `json:"hookEventName"`
			Decision struct {
				Behavior           string          `json:"behavior"`
				UpdatedPermissions json.RawMessage `json:"updatedPermissions"`
			} `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(permissionOut.Bytes(), &answer); err != nil ||
		answer.HookSpecificOutput.Event != "PermissionRequest" || answer.HookSpecificOutput.Decision.Behavior != "allow" ||
		answer.HookSpecificOutput.Decision.UpdatedPermissions != nil {
		t.Fatalf("owner decision = %q, %v", permissionOut.String(), err)
	}

	var retryRequest, previousAttempt string
	for _, test := range []struct {
		callID string
		before string
		event  string
		after  actiongate.Status
	}{
		{callID: "toolu_1", event: "PostToolUse", after: actiongate.Spent},
		{callID: "toolu_2", before: "ask", event: "PostToolUseFailure", after: actiongate.Approved},
		{callID: "toolu_3", before: "allow", event: "PostToolUse", after: actiongate.Spent},
	} {
		if test.before != "" {
			if got := decision(test.callID); got != test.before {
				t.Fatalf("%s decision = %q, want %s", test.callID, got, test.before)
			}
		}
		if out := call(test.callID, test.event); out != "" {
			t.Fatalf("%s output = %q", test.event, out)
		}
		wantRequest := ""
		if test.before == "allow" {
			wantRequest = retryRequest
		}
		found := false
		for _, request := range gateRequests(t, home) {
			if wantRequest != "" {
				if request.ID != wantRequest {
					continue
				}
			} else if request.ToolCallID != test.callID {
				continue
			}
			found = true
			if request.Status != test.after {
				t.Fatalf("%s state = %+v, want %s", test.event, request, test.after)
			}
			if test.event == "PostToolUseFailure" {
				retryRequest, previousAttempt = request.ID, request.Attempt
			}
			if wantRequest != "" && request.Attempt == previousAttempt {
				t.Fatalf("retry reused audit attempt %q", previousAttempt)
			}
		}
		if !found || test.before == "allow" && retryRequest == "" {
			t.Fatalf("%s did not resolve its approval", test.callID)
		}
	}
	if got := decision("toolu_4"); got != "ask" {
		t.Fatalf("spent retry decision = %q, want ask", got)
	}
	raw, err := os.ReadFile(filepath.Join(home, ".amq", "extensions", "actiongate", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("gh pr merge 42")) {
		t.Fatal("raw command entered approval audit state")
	}
}

func TestGateNoPromptApprovalCannotBeLedgerCreated(t *testing.T) {
	for _, rowMode := range []string{"bypassPermissions", "default"} {
		t.Run(rowMode, func(t *testing.T) {
			home, cwd := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("AM_ROOT", "")
			t.Setenv("AM_ME", "")
			for _, name := range []string{"AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID"} {
				t.Setenv(name, "")
				if err := os.Unsetenv(name); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv(binding.EnvPath, "")
			if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".amq", "one-way-actions.json"), []byte("{\"enabled\":true}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := binding.WriteNamed(binding.Binding{Name: "gate-e2e", Carrier: binding.CarrierNative, Harness: "claude",
				Root: t.TempDir(), Target: "fixture-target", NativeSession: "gate-session", BoundAt: "2026-12-10T00:00:00Z"}); err != nil {
				t.Fatal(err)
			}
			call := func(id string) string {
				raw, err := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "session_id": "gate-session", "permission_mode": "bypassPermissions", "cwd": cwd,
					"tool_use_id": id, "tool_name": "Bash", "tool_input": map[string]any{"command": "gh pr merge 42"}})
				if err != nil {
					t.Fatal(err)
				}
				var out bytes.Buffer
				claudeSubcommand([]string{"gate-hook"}, strings.NewReader(string(raw)), &out)
				return out.String()
			}
			_ = call("toolu_1")
			path := filepath.Join(amqhome.Under(home), "extensions", "actiongate", "state.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var state map[string]any
			if err := json.Unmarshal(raw, &state); err != nil {
				t.Fatal(err)
			}
			for _, value := range state["requests"].(map[string]any) {
				request := value.(map[string]any)
				request["status"], request["evidence_channel"], request["decided_at"] = "approved", "terminal", time.Now().UTC().Format(time.RFC3339Nano)
				request["permission_mode"] = rowMode
			}
			raw, err = json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if out := call("toolu_2"); strings.Contains(out, `"permissionDecision":"allow"`) {
				t.Fatalf("no-prompt approval was created by a ledger edit: %s", out)
			}
		})
	}
}

func gateRequests(t *testing.T, home string) []actiongate.Request {
	t.Helper()
	root, err := gateconfig.OpenNativeRoot(amqhome.Under(home))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	requests, err := actiongate.NewStore(root, actiongate.RootScope{}).List(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return requests
}
