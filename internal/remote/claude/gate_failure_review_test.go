package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
)

func TestGateHookMissingExecutableAsksWithPresentPolicy(t *testing.T) {
	// Regression: absence of the installed executable used to exit zero without
	// a decision, including when an operator had enabled the gate.
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	command := gateHookCommand(t, home, filepath.Join(home, "missing-amq"))
	var output bytes.Buffer
	process := exec.Command("/bin/sh", "-c", command)
	process.Stdin = strings.NewReader(gatePayload(cwd, "gh pr merge 42"))
	process.Stdout = &output
	if err := process.Run(); err != nil {
		t.Fatalf("gate guard: %v", err)
	}
	event, decision, reason := gateResponse(t, output.String())
	if event != "PreToolUse" || decision != "ask" || reason == "" {
		t.Fatalf("missing executable response = %q", output.String())
	}
	if err := os.Remove(filepath.Join(home, ".amq", "one-way-actions.json")); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	process = exec.Command("/bin/sh", "-c", command)
	process.Stdin = strings.NewReader(gatePayload(cwd, "gh pr merge 42"))
	process.Stdout = &output
	if err := process.Run(); err != nil || output.Len() != 0 {
		t.Fatalf("absent policy: err=%v output=%q", err, output.String())
	}
}

func TestGateHookDiscoveryDeadlineLeavesTimeForHarness(t *testing.T) {
	// Discovery (3 s) and the approval write must fit in the installed hook
	// limit. The write can take seconds on a slow disk (CI job 161773250884
	// needed 5.5 s in total). Late directory evidence must not create a
	// reusable approval identity.
	for _, test := range []struct {
		name, command string
		incomplete    bool
	}{
		{name: "pull request", command: "gh pr merge 42"},
		{name: "directory evidence", command: "cd ./sub && rm -f ../x", incomplete: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			home, cwd := t.TempDir(), t.TempDir()
			enableGateForTest(t, home)
			bin := t.TempDir()
			git := filepath.Join(bin, "git")
			if err := os.WriteFile(git, []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			started := time.Now()
			var output bytes.Buffer
			if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, test.command)), &output); code != 0 {
				t.Fatalf("exit = %d", code)
			}
			if elapsed := time.Since(started); elapsed > gateHookTimeout*time.Second {
				t.Fatalf("discovery consumed the harness deadline: %v", elapsed)
			}
			_, decision, _ := gateResponse(t, output.String())
			if decision != "ask" {
				t.Fatalf("late discovery response = %q", output.String())
			}
			requests := pendingGateRequests(t, home)
			if len(requests) != 1 || requests[0].Status != actiongate.Pending || requests[0].DirectoryEvidenceIncomplete != test.incomplete {
				t.Fatalf("late discovery stored requests = %+v", requests)
			}
		})
	}
}

func gateHookCommand(t *testing.T, home, bin string) string {
	t.Helper()
	entry := gateHookEntry(home, bin, gateHookType)
	var group struct {
		Hooks []struct{ Command string } `json:"hooks"`
	}
	if err := json.Unmarshal(entry, &group); err != nil || len(group.Hooks) != 1 {
		t.Fatalf("gate hook entry: %s, %v", entry, err)
	}
	return group.Hooks[0].Command
}
