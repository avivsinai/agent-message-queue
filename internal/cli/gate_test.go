package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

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

func TestGateCheckUsesTheNativePolicy(t *testing.T) {
	cwd := t.TempDir()
	nativeGatePolicy(t, `{"enabled":true}`)
	result := checkGateForTest(t, gateCall(cwd, "Bash", map[string]string{"command": "gh pr merge 11"}), "terminal")
	if result.Decision != gate.Ask || result.Action != "pr_merge" {
		t.Fatalf("merge = %+v, want ask", result)
	}
	result = checkGateForTest(t, gateCall(cwd, "Bash", map[string]string{"command": "make test"}), "terminal")
	if result.Decision != gate.Allow {
		t.Fatalf("ordinary command = %+v, want allow", result)
	}
	result = checkGateForTest(t, gateCall(cwd, "Bash", map[string]string{"command": "gh pr merge 11"}), "")
	if result.Decision != gate.Deny {
		t.Fatalf("merge without an owner channel = %+v, want deny", result)
	}
	result = checkGateForTest(t, gateCall(cwd, "Bash", map[string]string{"command": "gh pr merge 11", "owner_approval": "yes"}), "terminal")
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

func TestGateCheckEmitsRedactedDisplayInput(t *testing.T) {
	nativeGatePolicy(t, `{"enabled":true}`)
	result := checkGateForTest(t, gateCall(t.TempDir(), "Bash", map[string]string{"command": "GH_TOKEN=fixture-cli-secret gh pr merge 11"}), "terminal")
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
		{command: "gh pr merge 11", decision: gate.Ask},
	} {
		result := checkGateForTest(t, gateCall(t.TempDir(), "Bash", map[string]string{"command": test.command}), "terminal")
		if result.Decision != test.decision {
			t.Errorf("%s decision = %q, want %q", test.command, result.Decision, test.decision)
		}
	}
}

func TestGateCheckHeldLogLockKeepsDecisions(t *testing.T) {
	for _, test := range []struct {
		command  string
		decision string
	}{
		{command: "make test", decision: gate.Allow},
		{command: "gh pr merge 11", decision: gate.Ask},
	} {
		t.Run(test.decision, func(t *testing.T) {
			nativeGatePolicy(t, `{"enabled":true}`)
			home := os.Getenv("HOME")
			release, ok, err := lock.TryExclusive(filepath.Join(home, ".amq", "gate-decisions.jsonl.lock"))
			if err != nil || !ok {
				t.Fatalf("fixture lock: ok=%v err=%v", ok, err)
			}
			type outcome struct {
				output string
				err    error
			}
			done := make(chan outcome, 1)
			call := gateCall(t.TempDir(), "Bash", map[string]string{"command": test.command})
			go func() {
				var output bytes.Buffer
				err := runGateCheck([]string{"--json", "--owner-channel", "terminal"}, strings.NewReader(call), &output)
				done <- outcome{output: output.String(), err: err}
			}()
			var got outcome
			select {
			case got = <-done:
				release()
			case <-time.After(3 * time.Second):
				release()
				t.Fatal("gate check stayed blocked behind the held log lock")
			}
			if got.err != nil {
				t.Fatalf("gate check: %v", got.err)
			}
			var result gate.Result
			if err := json.Unmarshal([]byte(got.output), &result); err != nil {
				t.Fatalf("output %q: %v", got.output, err)
			}
			if result.Decision != test.decision {
				t.Fatalf("decision = %q, want %q", result.Decision, test.decision)
			}
			if _, err := os.Stat(filepath.Join(home, ".amq", "gate-decisions.jsonl")); !os.IsNotExist(err) {
				t.Fatalf("timed-out log attempt added a record: %v", err)
			}
		})
	}
}

func TestGateCheckFailsClosedOnInvalidPolicy(t *testing.T) {
	nativeGatePolicy(t, "not JSON")
	result := checkGateForTest(t, gateCall(t.TempDir(), "Read", map[string]string{"file_path": "/etc/hosts"}), "terminal")
	if result.Decision != gate.Deny || !strings.Contains(result.Reason, "native gate policy") {
		t.Fatalf("invalid policy = %+v", result)
	}
}

func TestGateCheckDisabledPolicyLeavesOrdinaryPermissionsAlone(t *testing.T) {
	result := checkGateForTest(t, gateCall(t.TempDir(), "Bash", map[string]string{"command": "gh pr merge 11"}), "terminal")
	if result.Decision != gate.Allow {
		t.Fatalf("missing policy = %+v", result)
	}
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
}
