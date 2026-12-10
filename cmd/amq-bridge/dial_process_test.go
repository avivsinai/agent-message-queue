//go:build unix

package main

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
)

func TestDialTimeoutKillsTransportGroupAndPreservesStdin(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "amq-bridge")
	build := exec.Command("go", "build", "-o", bin, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build bridge: %v\n%s", err, output)
	}
	dir := t.TempDir()
	pids := filepath.Join(dir, "pids")
	argv := filepath.Join(dir, "argv")
	ready := filepath.Join(dir, "ready")
	script := filepath.Join(dir, "fake-transport")
	body := `#!/bin/bash
printf '%s\n' "$@" > "$FAKE_ARGV"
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
	if _, err := bridge.SaveDialConfig(cfg); err != nil {
		t.Fatal(err)
	}
	callerInput, callerOutput, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = callerInput.Close() }()
	defer func() { _ = callerOutput.Close() }()
	const sentinel = "CALLER-STDIN-SENTINEL\n"
	if _, err := callerOutput.Write([]byte(sentinel)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "sync", "--root", root, "--peer", "linux", "--dial")
	cmd.Stdin = callerInput
	err = cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("dial process exceeded test context: %v", ctx.Err())
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 4 {
		t.Fatalf("dial error = %v, want exit 4", err)
	}
	preserved := make(chan string, 1)
	go func() {
		line, readErr := bufio.NewReader(callerInput).ReadString('\n')
		if readErr != nil {
			preserved <- "read error: " + readErr.Error()
			return
		}
		preserved <- line
	}()
	select {
	case line := <-preserved:
		if line != sentinel {
			t.Fatalf("caller stdin = %q, want preserved sentinel", line)
		}
	case <-time.After(time.Second):
		t.Fatal("caller stdin was drained or closed")
	}
	args, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	want := "pod\n--\n/opt/amq/amq-bridge\nlisten\n--root\n/srv/amq\n--peer\nmac\n--stdio\n--timeout\n1s\n"
	if string(args) != want {
		t.Fatalf("argv = %q, want %q", args, want)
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
