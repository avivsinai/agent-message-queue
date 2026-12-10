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

func TestDialTimeoutKillsTransportGroupAndPreservesStdin(t *testing.T) {
	dir := t.TempDir()
	pids := filepath.Join(dir, "pids")
	argv := filepath.Join(dir, "argv")
	stdinState := filepath.Join(dir, "stdin")
	ready := filepath.Join(dir, "ready")
	script := filepath.Join(dir, "fake-transport")
	body := `#!/bin/bash
printf '%s\n' "$@" > "$FAKE_ARGV"
if [ "$1" = stdin-probe ]; then
  if IFS= read -r extra; then echo drained > "$FAKE_STDIN"; else echo eof > "$FAKE_STDIN"; fi
  exit 0
fi
if IFS= read -r -t 0 extra; then echo drained > "$FAKE_STDIN"; else echo eof > "$FAKE_STDIN"; fi
echo "fake listener waiting" >&2
echo "$$" >> "$FAKE_PIDS"
sh -c 'echo $$ >> "$FAKE_PIDS"; exec sleep 30' &
touch "$FAKE_READY"
exec sleep 30
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_PIDS", pids)
	t.Setenv("FAKE_ARGV", argv)
	t.Setenv("FAKE_STDIN", stdinState)
	t.Setenv("FAKE_READY", ready)
	root := newBridgeRoot(t, "local")
	writeHostID(t, root, "mac")
	if err := bridge.WriteIdentity(root, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	if err := ensurePeerAndTrust(t, root, "linux", [32]byte{2}); err != nil {
		t.Fatal(err)
	}
	cfg := bridge.DialConfig{
		Root: root, Peer: "linux", RemoteRoot: "/srv/amq", RemoteBin: "/opt/amq/amq-bridge",
		Argv: []string{script, "pod", "--"}, Path: os.Getenv("PATH"), Timeout: time.Second, Interval: time.Second,
	}
	result := make(chan error, 1)
	go func() { result <- runDialExchange(cfg.Root, "linux", cfg) }()
	for deadline := time.Now().Add(time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("dial ended before readiness: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("fake transport did not become ready")
		}
	}
	started := time.Now()
	err := <-result
	if !errors.Is(err, errDialTimeout) || !strings.Contains(err.Error(), "fake listener waiting") {
		t.Fatalf("dial error = %v", err)
	}
	if time.Since(started) > 3*time.Second {
		t.Fatalf("timeout took %s after readiness", time.Since(started))
	}
	args, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	want := "pod\n--\n/opt/amq/amq-bridge\nlisten\n--root\n/srv/amq\n--peer\nmac\n--stdio\n--timeout\n1s\n"
	if string(args) != want {
		t.Fatalf("argv = %q, want %q", args, want)
	}
	state, err := os.ReadFile(stdinState)
	if err != nil || strings.TrimSpace(string(state)) != "eof" {
		t.Fatalf("transport stdin = %q, %v; caller stdin must not be inherited", state, err)
	}
	raw, err := os.ReadFile(pids)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range strings.Fields(string(raw)) {
		pid, convErr := strconv.Atoi(text)
		if convErr != nil {
			t.Fatal(convErr)
		}
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			err := syscall.Kill(pid, 0)
			if errors.Is(err, syscall.ESRCH) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("pid %d survived process-group timeout", pid)
			}
		}
	}
}
