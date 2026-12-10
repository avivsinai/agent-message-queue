//go:build unix

package main

import (
	"errors"
	"io"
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
echo "fake listener waiting" >&2
echo "$$" >> "$FAKE_PIDS"
sh -c 'echo $$ >> "$FAKE_PIDS"; exec sleep 30' &
touch "$FAKE_READY"
while IFS= read -r line; do
  case "$line" in *CALLER-STDIN-SENTINEL*) echo drained > "$FAKE_STDIN";; esac
done
echo eof > "$FAKE_STDIN"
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
	callerInput, callerOutput := io.Pipe()
	defer func() { _ = callerOutput.Close() }()
	go func() { _, _ = callerOutput.Write([]byte("CALLER-STDIN-SENTINEL\n")) }()
	go func() { result <- runDialExchange(cfg.Root, "linux", cfg, callerInput) }()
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
	state, readErr := os.ReadFile(stdinState)
	if readErr == nil && strings.TrimSpace(string(state)) == "drained" {
		t.Fatal("transport consumed the distinct caller-stdin sentinel")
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
