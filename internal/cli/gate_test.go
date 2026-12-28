package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

const testGateMergeCommand = "gh pr merge 11 --repo github.com/example/project --match-head-commit 0123456789abcdef0123456789abcdef01234567"

func gateCall(cwd, tool string, input any) string {
	data, err := json.Marshal(gateInput{Cwd: cwd, ToolName: tool, ToolInput: mustRawJSON(input)})
	if err != nil {
		panic(err)
	}
	return string(data)
}

func mustRawJSON(value any) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

func nativeGatePolicy(t *testing.T, content string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), ".amq")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Dir(dir))
	t.Setenv("AM_ROOT", "")
	clearGatePinForTest(t)
	if err := os.WriteFile(filepath.Join(dir, "one-way-actions.json"), []byte(content), 0x180); err != nil {
		t.Fatal(err)
	}
}

func checkGateForTest(t *testing.T, call string, ownerChannel string) gate.Result {
	t.Helper()
	args := []string{"--json"}
	if ownerChannel != "" {
		args = append(args, "--owner-channel", ownerChannel)
	}
	var output bytes.Buffer
	if err := runGateCheck(args, strings.NewReader(call), &output); err != nil {
		t.Fatal(err)
	}
	var result gate.Result
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatalf("invalid output %q: %v", output.String(), err)
	}
	return result
}

func TestGateCheckInvalidBashInputKeepsToolTarget(t *testing.T) {
	cwd := t.TempDir()
	nativeGatePolicy(t, `{"enabled":true}`)
	for _, input := range []string{`{}`, `""`, `null`, `42`, `"text"`} {
		t.Run(input, func(t *testing.T) {
			call := `{"cwd":` + strconv.Quote(cwd) + `,"tool_name":"Bash","tool_input":` + input + `}`
			result := checkGateForTest(t, call, "terminal")
			if result.Decision != gate.Deny || result.Action != "invalid_tool_input" || result.Target != "Bash" {
				t.Fatalf("invalid input = %+v, want denied Bash target", result)
			}
		})
	}
}

func TestGateCheckUsesTheNativePolicy(t *testing.T) {
	cwd := t.TempDir()
	nativeGatePolicy(t, `{"enabled":true}`)
	result := checkGateForTest(t, gateCall(cwd, "Bash", map[string]string{"command": testGateMergeCommand}), "terminal")
	if result.Decision != gate.Ask || result.Action != "pr_merge" {
		t.Fatalf("merge = %+v, want ask", result)
	}
	result = checkGateForTest(t, gateCall(cwd, "Bash", map[string]string{"command": "make test"}), "terminal")
	if result.Decision != gate.Allow {
		t.Fatalf("ordinary command = %+v, want allow", result)
	}
	result = checkGateForTest(t, gateCall(cwd, "Bash", map[string]string{"command": testGateMergeCommand}), "")
	if result.Decision != gate.Deny {
		t.Fatalf("merge without an owner channel = %+v, want deny", result)
	}
	result = checkGateForTest(t, gateCall(cwd, "Bash", map[string]string{"command": testGateMergeCommand, "owner_approval": "yes"}), "terminal")
	if result.Decision != gate.Ask {
		t.Fatalf("agent text was read as a decision: %+v", result)
	}
	data, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".amq", "gate-decisions.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 4 {
		t.Fatalf("gate log lines = %d, want 4: %s", len(lines), data)
	}
	for i, want := range []struct{ decision, rule string }{{"ask", "pr_merge"}, {"allow", ""}, {"deny", "pr_merge"}, {"ask", "pr_merge"}} {
		var record map[string]string
		if err := json.Unmarshal([]byte(lines[i]), &record); err != nil {
			t.Fatal(err)
		}
		if record["decision"] != want.decision || record["rule_id"] != want.rule || record["tool_name"] != "Bash" || record["time"] == "" {
			t.Errorf("record %d = %+v, want %s/%s", i, record, want.decision, want.rule)
		}
	}
	if strings.Contains(string(data), "gh pr merge 11") || strings.Contains(string(data), cwd) || strings.Contains(string(data), "owner_approval") {
		t.Fatalf("gate log contains arguments or paths: %s", data)
	}
}

func TestGateCheckAsksForAddedDefaultRules(t *testing.T) {
	nativeGatePolicy(t, `{"enabled":true}`)
	cwd := t.TempDir()
	for _, tc := range []struct {
		name   string
		tool   string
		input  map[string]string
		action string
	}{
		{"ready", "Bash", map[string]string{"command": "gh pr ready 11"}, "pr_ready"},
		{"edit", "Bash", map[string]string{"command": "gh pr edit 11 --title 'Ready'"}, "pr_edit"},
		{"review body", "Bash", map[string]string{"command": "gh pr review 11 --comment --body 'needs work'"}, "pr_review"},
		{"glab update", "Bash", map[string]string{"command": "glab mr update 11 --ready"}, "mr_edit"},
		{"glab comment", "Bash", map[string]string{"command": "glab mr comment 11 -m 'note'"}, "external_message"},
		{"glab delete", "Bash", map[string]string{"command": "glab mr delete 11"}, "mr_delete"},
		{"glab revoke", "Bash", map[string]string{"command": "glab mr revoke 11"}, "mr_revoke"},
		{"glab unapprove", "Bash", map[string]string{"command": "glab mr unapprove 11"}, "mr_unapprove"},
		{"forced worktree removal", "Bash", map[string]string{"command": "git worktree remove --force ../old-seat"}, "worktree_remove_force"},
		{"recursive clean", "Bash", map[string]string{"command": "git clean -fd -- 'build dir'"}, "clean_destructive"},
		{"Claude settings", "Edit", map[string]string{"file_path": ".claude/settings.local.json"}, "agent_config_change"},
		{"Codex config", "Write", map[string]string{"file_path": "/home/example/.codex/config.toml"}, "agent_config_change"},
		{"Codex rule", "Write", map[string]string{"file_path": ".codex/rules/default.rules"}, "agent_config_change"},
		{"submodule config", "Edit", map[string]string{"file_path": ".git/modules/cache/config"}, "repository_routing_change"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := checkGateForTest(t, gateCall(cwd, tc.tool, tc.input), "terminal")
			if result.Decision != gate.Ask || result.Action != tc.action {
				t.Fatalf("gate check = %+v, want %s ask", result, tc.action)
			}
		})
	}
}

func TestGateCheckEmitsRedactedDisplayInput(t *testing.T) {
	nativeGatePolicy(t, `{"enabled":true}`)
	result := checkGateForTest(t, gateCall(t.TempDir(), "Bash", map[string]string{"command": "GH_TOKEN=fixture-cli-secret " + testGateMergeCommand}), "terminal")
	if result.Decision != gate.Ask || strings.Contains(result.DisplayInput, "fixture-cli-secret") || !strings.Contains(result.DisplayInput, "GH_TOKEN=***") {
		t.Fatalf("display input = %q", result.DisplayInput)
	}
}

func TestGateCheckHomeFailureDoesNotChangeDecision(t *testing.T) {
	t.Setenv("HOME", "")
	var output bytes.Buffer
	if err := runGateCheck([]string{"--root", t.TempDir(), "--json"}, strings.NewReader(gateCall(t.TempDir(), "Bash", map[string]string{"command": "make test"})), &output); err != nil {
		t.Fatalf("home failure changed the decision: %v", err)
	}
	if !strings.Contains(output.String(), `"decision":"allow"`) {
		t.Fatalf("output = %q, want allow", output.String())
	}
}

func TestGateCheckLogFailureKeepsDecisions(t *testing.T) {
	nativeGatePolicy(t, `{"enabled":true}`)
	if err := os.Mkdir(filepath.Join(os.Getenv("HOME"), ".amq", "gate-decisions.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		command  string
		decision string
	}{
		{command: "make test", decision: gate.Allow},
		{command: testGateMergeCommand, decision: gate.Ask},
	} {
		result := checkGateForTest(t, gateCall(t.TempDir(), "Bash", map[string]string{"command": test.command}), "terminal")
		if result.Decision != test.decision {
			t.Errorf("%s decision = %q, want %q", test.command, result.Decision, test.decision)
		}
	}
}

func TestGateCheckFailsClosedOnInvalidPolicy(t *testing.T) {
	nativeGatePolicy(t, "not JSON")
	result := checkGateForTest(t, gateCall(t.TempDir(), "Read", map[string]string{"file_path": "/etc/hosts"}), "terminal")
	if result.Decision != gate.Deny || !strings.Contains(result.Reason, "native gate policy") {
		t.Fatalf("invalid policy = %+v", result)
	}
}

func TestGateCheckDisabledOrMissingPolicyHasNoLoggingEffect(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		nativeGatePolicy(t, `{"enabled":false}`)
		result := checkGateForTest(t, gateCall(t.TempDir(), "Bash", map[string]string{"command": "gh pr merge 11"}), "terminal")
		if result.Decision != gate.Allow {
			t.Fatalf("disabled policy = %+v", result)
		}
		for _, name := range []string{"gate-decisions.jsonl", "gate-decisions.jsonl.lock"} {
			if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), ".amq", name)); !os.IsNotExist(err) {
				t.Fatalf("disabled policy created %s: %v", name, err)
			}
		}
	})
	t.Run("missing", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), "home")
		t.Setenv("HOME", home)
		t.Setenv("AM_ROOT", "")
		clearGatePinForTest(t)
		result := checkGateForTest(t, gateCall(t.TempDir(), "Bash", map[string]string{"command": "gh pr merge 11"}), "terminal")
		if result.Decision != gate.Allow {
			t.Fatalf("missing policy = %+v", result)
		}
		if _, err := os.Stat(filepath.Join(home, ".amq")); !os.IsNotExist(err) {
			t.Fatalf("missing policy created an AMQ home: %v", err)
		}
	})
}

func TestGateStatusReportsHarnessAdapters(t *testing.T) {
	var output bytes.Buffer
	if err := runGateStatus([]string{"--json"}, &output); err != nil {
		t.Fatal(err)
	}
	var statuses []gateStatus
	if err := json.Unmarshal(output.Bytes(), &statuses); err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 4 || statuses[0].Harness != "claude" || !statuses[0].Adapter {
		t.Fatalf("statuses = %+v", statuses)
	}
	if statuses[1].Harness != "pi" || !statuses[1].Adapter || statuses[1].Seam != "tool_call" {
		t.Fatalf("pi adapter = %+v, want the tool_call adapter", statuses[1])
	}
	for i, harness := range []string{"codex", "agy"} {
		if statuses[i+2].Harness != harness || statuses[i+2].Adapter {
			t.Fatalf("unsupported harness = %+v", statuses[i+2])
		}
	}
	// Codex documents a PreToolUse hook; the status said that it has none
	// (agent-message-queue-e4lw.5).
	if reason := statuses[2].Reason; !strings.Contains(reason, "AMQ installs no pre-tool hook") {
		t.Fatalf("codex reason = %q", reason)
	}
}
