//go:build linux

package launch

import (
	"os"
	"path/filepath"
	"testing"
)

// CI run 50682584902: a thread-group leader can be Z during exec while another
// task is live. The recorded holder is still valid, not stale.
func TestHolderSurvivesDeadLeaderWithLiveTask(t *testing.T) {
	proc := t.TempDir()
	pid := 4242
	leader := filepath.Join(proc, "4242")
	if err := os.MkdirAll(filepath.Join(leader, "task", "4242"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(leader, "task", "4243"), 0o755); err != nil {
		t.Fatal(err)
	}
	stat := func(state string) []byte {
		return []byte("4242 (amq __launch-exec) " + state + " 1 1 1 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 123456 0 0")
	}
	for tid, state := range map[string]string{"4242": "Z", "4243": "R"} {
		if err := os.WriteFile(filepath.Join(leader, "task", tid, "stat"), stat(state), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	info := inspectProcessStatAt(proc, pid, processInfo{PID: pid, Running: true, BootID: "boot-test"}, stat("Z"))
	if info.InspectError != nil {
		t.Fatalf("inspect holder: %v", info.InspectError)
	}
	state, detail := classifyHolder(HolderIdentity{PID: pid, ProcessStart: "123456", BootID: "boot-test"}, info)
	if state != LeaseValid {
		t.Fatalf("holder = %s (%s), want valid: %+v", state, detail, info)
	}
}
