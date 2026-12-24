//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
)

func TestDialChildExitDoesNotLeaveStderrWaitOrDescendant(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "transport")
	pidPath := filepath.Join(dir, "pid")
	body := `#!/bin/sh
sh -c 'echo $$ > "$1"; exec sleep 30' sh "$FAKE_PID" &
n=0; while [ "$n" -lt 2000 ] && [ ! -s "$FAKE_PID" ]; do sleep 0.01; n=$((n+1)); done
exit 0
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_PID", pidPath)
	root := newBridgeRoot(t, "local")
	writeHostID(t, root, "mac")
	if err := bridge.WriteIdentity(root, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	if err := ensurePeerAndTrust(t, root, "linux", [32]byte{2}); err != nil {
		t.Fatal(err)
	}
	cfg := bridge.DialConfig{Root: root, Peer: "linux", RemoteRoot: "/srv/amq", RemoteBin: "/bin/false",
		Argv: []string{script}, Path: os.Getenv("PATH"), Timeout: time.Second, Interval: time.Second}
	started := time.Now()
	err := runDialExchange(root, "linux", cfg)
	if err == nil || time.Since(started) > 3*time.Second {
		t.Fatalf("child exit cleanup = %v after %s", err, time.Since(started))
	}
	raw, readErr := os.ReadFile(pidPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	pid, convErr := strconv.Atoi(strings.TrimSpace(string(raw)))
	if convErr != nil {
		t.Fatal(convErr)
	}
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("descendant %d survived direct-child exit", pid)
		}
	}
}
