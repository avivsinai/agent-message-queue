package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func enableGateForTest(t *testing.T, home string) {
	t.Helper()
	dir := filepath.Join(home, ".amq")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "one-way-actions.json"), []byte(`{"enabled":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", "")
	for _, key := range []string{"AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID"} {
		// Setenv registers restoration of the agent's inherited pin.
		// Unset below models the native-session environment under test.
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
}

const testPullRequestHead = "0123456789abcdef0123456789abcdef01234567"
const testMergeCommand = "gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead

// withTestMergeHead keeps existing gate fixtures on the valid merge form.
// Missing-flag tests use gatePayloadRaw so the fixture cannot hide the denial.
func withTestMergeHead(command string) string {
	if strings.Contains(command, "--match-head-commit") {
		return command
	}
	repo := " --repo github.com/example/project"
	if strings.Contains(command, "--repo") || strings.Contains(command, " -R") {
		repo = ""
	}
	for _, number := range []string{"42", "43"} {
		merge := "gh pr merge " + number
		command = strings.ReplaceAll(command, merge, merge+repo+" --match-head-commit "+testPullRequestHead)
	}
	return command
}

func gatePayload(cwd, command string) string {
	return gatePayloadRaw(cwd, withTestMergeHead(command))
}

func gatePayloadRaw(cwd, command string) string {
	return `{"hook_event_name":"PreToolUse","session_id":"fixture-session","permission_mode":"default","cwd":` + mustJSON(cwd) + `,"tool_use_id":"toolu_fixture","tool_name":"Bash","tool_input":{"command":` + mustJSON(command) + `}}`
}

func gatePayloadWithPermissionMode(cwd, command, mode string) string {
	return strings.Replace(gatePayload(cwd, command), `"permission_mode":"default"`, `"permission_mode":`+mustJSON(mode), 1)
}

func gatePayloadWithoutPermissionMode(cwd, command string) string {
	return strings.Replace(gatePayload(cwd, command), `"permission_mode":"default",`, "", 1)
}

func mustJSON(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func testMergeInput() json.RawMessage {
	return json.RawMessage(`{"command":"` + testMergeCommand + `"}`)
}

func TestGateHookReasonRedactsCredentials(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "GH_TOKEN=fixture-dialog-secret gh pr merge 42")), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	_, decision, reason := gateResponse(t, output.String())
	if decision != "ask" || strings.Contains(reason, "fixture-dialog-secret") || !strings.Contains(reason, "GH_TOKEN=***") {
		t.Fatalf("hook reason exposed credentials: %q", output.String())
	}
}

func TestGateHookReasonRedactsBareToken(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	var output bytes.Buffer
	token := testenv.FakeToken("ghp_", 36)
	command := "gh pr merge 42 --body " + token
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, command)), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if _, _, reason := gateResponse(t, output.String()); strings.Contains(reason, token) {
		t.Fatalf("hook reason exposed a bare token: %q", reason)
	}
}

func gateResponse(t *testing.T, output string) (event, decision, reason string) {
	t.Helper()
	var raw struct {
		HookSpecificOutput struct {
			Event    string `json:"hookEventName"`
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(output), &raw); err != nil {
		t.Fatalf("invalid hook output %q: %v", output, err)
	}
	return raw.HookSpecificOutput.Event, raw.HookSpecificOutput.Decision, raw.HookSpecificOutput.Reason
}

func gateDecisionsForTest(t *testing.T, home string) []map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, ".amq", "gate-decisions.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var records []map[string]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var record map[string]string
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("invalid gate log line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

func claimRepo(t *testing.T) (repo, other string) {
	t.Helper()
	return claimRepoNamed(t, "other")
}

func claimRepoNamed(t *testing.T, name string) (repo, other string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, other = filepath.Join(base, "repo"), filepath.Join(base, name)
	for _, args := range [][]string{
		{"init", "-b", "feature", repo},
		{"-C", repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial"},
		{"-C", repo, "worktree", "add", "-b", "claimed", other},
	} {
		command := exec.Command("git", args...)
		command.Dir = base
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	return repo, other
}

func TestGateHookShowsClaimingWorktreeOnlyInReason(t *testing.T) {
	home := t.TempDir()
	enableGateForTest(t, home)
	repo, other := claimRepo(t)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(repo, "git push origin HEAD:refs/heads/claimed")), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	_, decision, reason := gateResponse(t, output.String())
	if decision != "ask" || !strings.Contains(reason, other) {
		t.Fatalf("owner reason = %q; want claiming path", reason)
	}
	requests := pendingGateRequests(t, home)
	if len(requests) != 1 || strings.Contains(requests[0].Target, other) || !strings.Contains(requests[0].Target, "claimed") {
		t.Fatalf("stored target = %+v; want branch without raw path", requests)
	}
}

func TestGateHookUsesClaudePromptWithoutOwnerDecision(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &output); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	event, decision, reason := gateResponse(t, output.String())
	if event != "PreToolUse" || decision != "ask" || !strings.Contains(reason, "gh pr merge 42") {
		t.Fatalf("response = %q, %q, %q", event, decision, reason)
	}
	records := gateDecisionsForTest(t, home)
	if len(records) != 1 || records[0]["decision"] != "ask" || records[0]["rule_id"] != "pr_merge" || records[0]["tool_name"] != "Bash" {
		t.Fatalf("decision log = %+v", records)
	}
	data, err := os.ReadFile(filepath.Join(home, ".amq", "gate-decisions.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "gh pr merge 42") || strings.Contains(string(data), cwd) {
		t.Fatalf("decision log contains arguments or paths: %s", data)
	}
	requests := pendingGateRequests(t, home)
	if len(requests) != 1 || requests[0].EvidenceChannel != "" || requests[0].DecidedAt != nil {
		t.Fatalf("hook recorded an owner decision: %+v", requests)
	}
}

func TestGateHookMergeWithoutHeadDeniesBeforeReservation(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayloadRaw(cwd, "gh pr merge 42")), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	event, decision, reason := gateResponse(t, output.String())
	if decision != "deny" || !strings.Contains(reason, "--match-head-commit") {
		t.Fatalf("response = %q, %q, %q", event, decision, reason)
	}
	state := filepath.Join(home, ".amq", "extensions", "actiongate", "state.json")
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("missing head created approval state: %v", err)
	}
}

func TestGateHookIgnoresOrdinaryCallsAndMissingPolicy(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "make test")), &output); code != 0 || output.Len() != 0 {
		t.Fatalf("ordinary call: exit = %d, output = %q", code, output.String())
	}
	if err := os.Remove(filepath.Join(home, ".amq", "one-way-actions.json")); err != nil {
		t.Fatal(err)
	}
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &output); code != 0 || output.Len() != 0 {
		t.Fatalf("missing policy: exit = %d, output = %q", code, output.String())
	}
	records := gateDecisionsForTest(t, home)
	if len(records) != 1 || records[0]["decision"] != "allow" {
		t.Fatalf("ordinary enabled decision with no missing-policy record = %+v", records)
	}
}

func TestGateHookSubagentModelPolicy(t *testing.T) {
	required := `{"enabled":true,"require_subagent_model":true}`
	tests := []struct {
		name, policy, tool, input, mode, want string
	}{
		{name: "Agent requires a model", policy: required, tool: "Agent", input: `{"prompt":"research"}`, want: "deny"},
		{name: "Task requires a model", policy: required, tool: "Task", input: `{"prompt":"research"}`, want: "deny"},
		{name: "no prompt mode still denies", policy: required, tool: "Agent", input: `{"prompt":"research"}`, mode: "bypassPermissions", want: "deny"},
		{name: "Agent accepts a model", policy: required, tool: "Agent", input: `{"prompt":"research","model":"sonnet"}`, want: "allow"},
		{name: "Task accepts a model", policy: required, tool: "Task", input: `{"prompt":"research","model":"sonnet"}`, want: "allow"},
		{name: "model key is exact", policy: required, tool: "Agent", input: `{"prompt":"research","Model":"sonnet"}`, want: "deny"},
		{name: "fork inherits the parent model", policy: required, tool: "Agent", input: `{"prompt":"research","subagent_type":"fork"}`, want: "allow"},
		{name: "policy is opt in", policy: `{"enabled":true}`, tool: "Task", input: `{"prompt":"research"}`, want: "allow"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home, cwd := t.TempDir(), t.TempDir()
			enableGateForTest(t, home)
			if err := os.WriteFile(filepath.Join(home, ".amq", "one-way-actions.json"), []byte(tc.policy), 0o600); err != nil {
				t.Fatal(err)
			}
			mode := tc.mode
			if mode == "" {
				mode = "default"
			}
			payload := `{"hook_event_name":"PreToolUse","session_id":"fixture-session","permission_mode":` + mustJSON(mode) + `,"cwd":` + mustJSON(cwd) +
				`,"tool_use_id":"toolu_fixture","tool_name":` + mustJSON(tc.tool) + `,"tool_input":` + tc.input + `}`
			var output bytes.Buffer
			if code := RunGateHook(home, strings.NewReader(payload), &output); code != 0 {
				t.Fatalf("exit = %d", code)
			}
			if tc.want == "allow" {
				if output.Len() != 0 {
					t.Fatalf("decision output = %q; want ordinary allow", output.String())
				}
				return
			}
			_, decision, reason := gateResponse(t, output.String())
			if decision != tc.want || reason != "name a model for this subagent (model field)" {
				t.Fatalf("decision = %q, reason = %q", decision, reason)
			}
			if requests := pendingGateRequests(t, home); len(requests) != 0 {
				t.Fatalf("requests = %+v; want no approval state", requests)
			}
			approvalState := filepath.Join(home, ".amq", "extensions", "actiongate", "state.json")
			if _, err := os.Stat(approvalState); !os.IsNotExist(err) {
				t.Fatalf("approval state file: %v; want none", err)
			}
			if _, err := os.Stat(gateLearningStatePath(home)); !os.IsNotExist(err) {
				t.Fatalf("learning state: %v; want none", err)
			}
		})
	}
}

func TestGateHookRecursiveDeleteApproval(t *testing.T) {
	for _, tc := range []struct {
		name, command, action string
		allow                 bool
	}{
		{name: "recursive delete asks", command: "rm -rf build", action: "recursive_delete"},
		{name: "plain file delete stays ordinary", command: "rm file.txt", allow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, repo := t.TempDir(), t.TempDir()
			enableGateForTest(t, home)
			policy := []byte(`{"enabled":true,"require_recursive_delete_approval":true}`)
			if err := os.WriteFile(filepath.Join(home, ".amq", "one-way-actions.json"), policy, 0o600); err != nil {
				t.Fatal(err)
			}
			runGateGit(t, context.Background(), repo, "init", "-b", "main")
			runGateGit(t, context.Background(), repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial")
			var output bytes.Buffer
			if code := RunGateHook(home, strings.NewReader(gatePayload(repo, tc.command)), &output); code != 0 {
				t.Fatalf("exit = %d", code)
			}
			if tc.allow {
				if output.Len() != 0 {
					t.Fatalf("decision output = %q; want ordinary allow", output.String())
				}
				return
			}
			_, decision, _ := gateResponse(t, output.String())
			if decision != "ask" {
				t.Fatalf("decision = %q; want ask", decision)
			}
			requests := pendingGateRequests(t, home)
			if len(requests) != 1 || requests[0].Action != tc.action || requests[0].Status != "pending" {
				t.Fatalf("requests = %+v; want pending %s", requests, tc.action)
			}
			scope, err := openGateScope(home, "fixture-session")
			if err != nil {
				t.Fatal(err)
			}
			if err := scope.Store().DenyTool(requests[0].ID, requests[0].ToolCallID, "owner denied", time.Now()); err != nil {
				scope.Close()
				t.Fatal(err)
			}
			scope.Close()
			output.Reset()
			if code := RunGateHook(home, strings.NewReader(gatePayload(repo, tc.command)), &output); code != 0 {
				t.Fatalf("denied replay exit = %d", code)
			}
			_, decision, _ = gateResponse(t, output.String())
			if decision == "allow" {
				t.Fatal("owner denial authorized the repeated tool call")
			}
			// A retry may open a fresh ask, but the denied request never grants
			// execution. Only the terminal owner response can run the first call.
			denied := false
			for _, request := range pendingGateRequests(t, home) {
				if request.ID == requests[0].ID {
					denied = request.Status == "denied"
				}
			}
			if !denied {
				t.Fatalf("original request %s is not denied", requests[0].ID)
			}
		})
	}
}

func TestGateHookEmptyBashCommandKeepsInvalidInputAudit(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "")), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	requests := pendingGateRequests(t, home)
	if len(requests) != 1 || requests[0].Action != "invalid_tool_input" {
		t.Fatalf("requests = %+v; want invalid_tool_input audit", requests)
	}
}

// Field report: Claude saw a PreToolUse denial after an Edit returned the original file.
func TestGateHookCompletesCallsWithLargeResponses(t *testing.T) {
	response := `"tool_response":{"originalFile":"` + strings.Repeat("x", 1<<20) + `"}`
	for _, test := range []struct {
		event string
		want  actiongate.Status
	}{
		{gatePostHookType, actiongate.Spent},
		{gateFailureHookType, actiongate.Approved},
	} {
		t.Run(test.event, func(t *testing.T) {
			home, cwd := t.TempDir(), t.TempDir()
			enableGateForTest(t, home)
			call := `"session_id":"fixture-session","tool_use_id":"edit-1","cwd":` + mustJSON(cwd) +
				`,"permission_mode":"default","tool_name":"Edit","tool_input":{"file_path":".git/config","old_string":"a","new_string":"b"}`
			var output bytes.Buffer
			pre := `{"hook_event_name":"PreToolUse",` + call + `}`
			if code := RunGateHook(home, strings.NewReader(pre), &output); code != 0 {
				t.Fatalf("reserve edit: exit %d", code)
			}
			if _, decision, _ := gateResponse(t, output.String()); decision != "ask" {
				t.Fatalf("expected an approval request, got %q", decision)
			}
			output.Reset()
			// Exercise both orders. The event name can follow the entire response.
			fields := `"hook_event_name":` + mustJSON(test.event) + `,` + call
			input := `{` + fields + `,` + response + `}`
			if test.event == gateFailureHookType {
				input = `{` + response + `,` + fields + `}`
			}
			if code := RunGateHook(home, strings.NewReader(input), &output); code != 0 || output.Len() != 0 {
				t.Fatalf("completion exit = %d, output = %q", code, output.String())
			}
			if log := gateDecisionsForTest(t, home); len(log) != 1 || log[0]["decision"] != "ask" {
				t.Fatalf("expected only the original decision, got %v", log)
			}
			requests := pendingGateRequests(t, home)
			if len(requests) != 1 || requests[0].Status != test.want || requests[0].ActiveAttempt != "" {
				t.Fatalf("expected a completed %s request, got %+v", test.want, requests)
			}
		})
	}
}

func TestGateHookDeniesMalformedInputAndInvalidRootPolicy(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	for _, input := range []string{
		"not JSON",
		`{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{}}`,
		gatePayload(cwd, strings.Repeat("x", 1<<20)),
	} {
		var output bytes.Buffer
		if code := RunGateHook(home, strings.NewReader(input), &output); code != 0 {
			t.Fatalf("malformed input exit = %d", code)
		}
		_, decision, _ := gateResponse(t, output.String())
		if decision != "deny" {
			t.Fatalf("malformed input decision = %q", decision)
		}
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"one_way_actions":`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", root)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &output); code != 0 {
		t.Fatalf("invalid policy exit = %d", code)
	}
	_, decision, reason := gateResponse(t, output.String())
	if decision != "deny" || !strings.Contains(reason, "gate policy") {
		t.Fatalf("invalid policy = %s", output.String())
	}
}

func TestGateHookFailsClosedWhenItsDecisionCannotBeWritten(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), errorWriter{})
	if code != 2 {
		t.Fatalf("blocked output exit = %d, want 2", code)
	}
}

type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) { return 0, errors.New("closed output") }

func TestGateHookInstallAndUninstallRoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"model":"fixture"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "amq-remote")
	if err := os.WriteFile(bin, []byte("fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	changed, err := OptInGateHook(home, path, bin)
	if err != nil || !changed {
		t.Fatalf("install = %v, %v", changed, err)
	}
	installed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command   string `json:"command"`
				Timeout   int    `json:"timeout"`
				OnFailure string `json:"onFailure"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(installed, &settings); err != nil {
		t.Fatal(err)
	}
	groups := settings.Hooks["PreToolUse"]
	if len(groups) != 1 || len(groups[0].Hooks) != 1 || groups[0].Hooks[0].Timeout != 10 || groups[0].Hooks[0].OnFailure != "block" || !strings.Contains(groups[0].Hooks[0].Command, "claude gate-hook") {
		t.Fatalf("installed PreToolUse = %+v", groups)
	}
	record, err := ReadHookOptIn(path)
	if err != nil || record.Gate == nil || record.Gate.Bin != bin {
		t.Fatalf("opt-in = %+v, %v", record, err)
	}
	if changed, err = OptInGateHook(home, path, bin); err != nil || changed {
		t.Fatalf("repeat install = %v, %v", changed, err)
	}
	again, _ := os.ReadFile(path)
	if !bytes.Equal(installed, again) {
		t.Fatal("repeat install rewrote settings")
	}
	if err := OptOutHook(path, HookGate); err != nil {
		t.Fatal(err)
	}
	record, err = ReadHookOptIn(path)
	if err != nil || !record.GateRemoved || record.Gate != nil {
		t.Fatalf("removed opt-in = %+v, %v", record, err)
	}
}

// A Claude auto session sends a hook's ask to the permission prompt. The gate
// review found that AMQ refused there and said that no prompt exists
// (agent-message-queue-e4lw.5).
func TestGateAutoModeAsksTheOwner(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	policy := `{"enabled":true,"rules":[{"tool":"SubagentHandback","effect":"ask"}]}`
	if err := os.WriteFile(filepath.Join(home, ".amq", "one-way-actions.json"), []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	auto := func(callID, event string) string {
		return strings.Replace(gateCallPayload(cwd, callID, event, "gh pr merge 42"),
			`"permission_mode":"default"`, `"permission_mode":"auto"`, 1)
	}
	handback := strings.Replace(auto("toolu_handback", gateHookType), `"tool_name":"Bash"`, `"tool_name":"SubagentHandback"`, 1)
	for _, step := range []struct{ name, payload, want, reason string }{
		{name: "merge", payload: auto("toolu_first", gateHookType), want: "ask"},
		{name: "classifier denial", payload: auto("toolu_first", gateDeniedHookType)},
		{name: "same call after the denial", payload: auto("toolu_second", gateHookType), want: "ask"},
		{name: "tool that shows no prompt", payload: handback, want: "deny", reason: "runs SubagentHandback without a permission prompt"},
	} {
		var output bytes.Buffer
		if code := RunGateHook(home, strings.NewReader(step.payload), &output); code != 0 {
			t.Fatalf("%s exit = %d", step.name, code)
		}
		if step.want == "" {
			continue
		}
		if _, decision, reason := gateResponse(t, output.String()); decision != step.want || !strings.Contains(reason, step.reason) {
			t.Fatalf("%s = %q with reason %q, want %s", step.name, decision, reason, step.want)
		}
	}
}
