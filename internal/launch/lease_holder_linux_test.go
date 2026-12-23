//go:build linux

package launch

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// CI run 50682584902: a thread-group leader can be Z during exec while another
// task is live. The recorded holder is still valid, not stale.
func TestHolderSurvivesDeadLeaderWithLiveTask(t *testing.T) {
	statToken := func(state, token string) []byte {
		return []byte("4242 (amq __launch-exec) " + state + " 1 1 1 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 " + token + " 0 0")
	}
	stat := func(state string) []byte {
		return statToken(state, "123456")
	}
	for _, test := range []struct {
		name   string
		leader []byte
		tasks  map[string][]byte
		want   LeaseState
	}{
		{name: "live sibling", tasks: map[string][]byte{"4242": stat("Z"), "4243": stat("R")}, want: LeaseValid},
		{name: "reused leader", leader: statToken("Z", "654321"), tasks: map[string][]byte{"4242": stat("Z"), "4243": stat("R")}, want: LeaseStale},
		{name: "reaped task directory", want: LeaseStale},
		{name: "unreadable task evidence", tasks: map[string][]byte{"4242": []byte("malformed")}, want: LeaseUnverified},
	} {
		t.Run(test.name, func(t *testing.T) {
			proc := t.TempDir()
			pid := 4242
			for tid, data := range test.tasks {
				dir := filepath.Join(proc, "4242", "task", tid)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "stat"), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if test.leader == nil {
				test.leader = stat("Z")
			}
			if err := os.MkdirAll(filepath.Join(proc, "4242"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(proc, "4242", "stat"), test.leader, 0o600); err != nil {
				t.Fatal(err)
			}
			info := inspectProcessStatAt(proc, pid, processInfo{PID: pid, Running: true, BootID: "boot-test"}, stat("Z"))
			state, detail := classifyHolder(HolderIdentity{PID: pid, ProcessStart: "123456", BootID: "boot-test"}, info)
			if state != test.want {
				t.Fatalf("holder = %s (%s), want %s: %+v", state, detail, test.want, info)
			}
		})
	}
}

// agent-message-queue-exhw: exec can replace the leader between the task scan
// and the second leader read; that successor owns the original leader's id.
// The first read of the task stat is gone in every case, so the task scan
// finds nothing and only the leader re-read can find the replacement.
func TestLeaderReplacedByLiveTaskIsRunning(t *testing.T) {
	proc := t.TempDir()
	pid := 4242
	initial := []byte("4242 (amq) Z 1 1 1 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 123456 0 0")
	successor := []byte("4242 (amq) R 1 1 1 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 654321 0 0")
	if err := os.MkdirAll(filepath.Join(proc, "4242", "task", "4243"), 0o755); err != nil {
		t.Fatal(err)
	}
	taskStatPath := filepath.Join(proc, "4242", "task", "4243", "stat")
	for name, firstTaskErr := range map[string]error{
		"gone":  os.ErrNotExist,
		"esrch": syscall.ESRCH,
	} {
		t.Run(name, func(t *testing.T) {
			var taskReads int
			readFile := func(path string) ([]byte, error) {
				switch path {
				case taskStatPath:
					taskReads++
					if taskReads == 1 {
						return nil, firstTaskErr
					}
					return nil, os.ErrNotExist
				case filepath.Join(proc, "4242", "stat"):
					return successor, nil
				default:
					return nil, os.ErrNotExist
				}
			}
			token, running, err := inspectProcessAt(proc, pid, initial, readFile)
			if err != nil || !running || token != "654321" {
				t.Fatalf("inspect = token %q, running %v, error %v; want live replacement", token, running, err)
			}
		})
	}
}
