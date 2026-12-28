package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/lock"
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
	// This is an execution-boundary regression: the old five-second receiver
	// deadline raced the five-second configured hook timeout. Late directory
	// evidence must not create a reusable approval identity.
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
			if elapsed := time.Since(started); elapsed > 4*time.Second {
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

func TestGateHookRefusesInsideHarnessDeadlineWhenStateIsLocked(t *testing.T) {
	// Regression for the late hook in CI job 161773250884: the approval-state
	// write had no deadline, so another holder of its lock or a slow disk could
	// keep the hook from answering before the harness stopped it.
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	t.Setenv("PATH", t.TempDir())
	meta := filepath.Join(home, ".amq", "meta")
	if err := os.Mkdir(meta, 0o700); err != nil {
		t.Fatal(err)
	}
	release, held, err := lock.TryExclusive(filepath.Join(meta, "config.lock"))
	if err != nil || !held {
		t.Fatalf("hold the state lock: held=%v err=%v", held, err)
	}
	unlock := sync.OnceFunc(release)
	defer unlock()
	// A hook without a deadline then fails this test instead of hanging it.
	defer time.AfterFunc(4500*time.Millisecond, unlock).Stop()
	started := time.Now()
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Fatalf("state write consumed the harness deadline: %v", elapsed)
	}
	if _, decision, reason := gateResponse(t, output.String()); decision != "deny" || reason == "" {
		t.Fatalf("late state write response = %q", output.String())
	}
	unlock()
	if requests := pendingGateRequests(t, home); len(requests) != 0 {
		t.Fatalf("refused call stored requests = %+v", requests)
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
