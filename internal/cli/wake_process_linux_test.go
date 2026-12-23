//go:build linux

package cli

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestLinuxProcStartTokenHandlesParensInCommand(t *testing.T) {
	fields := make([]string, 20)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0] = "S"
	fields[19] = "123456"
	stat := []byte("42 (amq wake ) with spaces) " + strings.Join(fields, " "))

	token, running, err := launch.InspectProcessStatAt(t.TempDir(), 42, stat)
	if err != nil {
		t.Fatalf("InspectProcessStatAt: %v", err)
	}
	if !running || token != "123456" {
		t.Fatalf("token = %q, running = %v; want 123456, true", token, running)
	}
}

// agent-message-queue-exhw: a self-updating wake can have a Z leader while a
// live thread is replacing its program image.
func TestWakeWithDeadLeaderAndLiveTaskIsRunning(t *testing.T) {
	proc := t.TempDir()
	pid := 4242
	stat := func(pid int, state, token string) []byte {
		return []byte(strconv.Itoa(pid) + " (amq) " + state + " 1 1 1 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 " + token + " 0 0")
	}
	for _, path := range []string{
		filepath.Join(proc, "4242", "stat"),
		filepath.Join(proc, "4242", "task", "4243", "stat"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, data := range map[string][]byte{
		filepath.Join(proc, "4242", "stat"):                 stat(pid, "Z", "123456"),
		filepath.Join(proc, "4242", "task", "4243", "stat"): stat(4243, "R", "123456"),
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// inspectWakeProcRecordAt reads the exe link; a missing one would count
	// as an inspect error even though the record is live.
	if err := os.Symlink("/usr/bin/amq", filepath.Join(proc, "4242", "exe")); err != nil {
		t.Fatal(err)
	}
	info := inspectWakeProcRecordAt(proc, pid)
	if !info.Running || info.StartToken != "123456" || info.InspectError != nil {
		t.Fatalf("wake = %+v, want running with start token", info)
	}
}
