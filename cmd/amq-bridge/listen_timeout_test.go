//go:build unix

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
)

func TestListenIdleTimeoutReturnsAndReleasesExchange(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "amq-bridge")
	build := exec.Command("go", "build", "-o", bin, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build bridge: %v\n%s", err, output)
	}
	root := newBridgeRoot(t, "local")
	ensureHostID(t, root, "mac")
	if err := bridge.WriteIdentity(root, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	if err := ensurePeerAndTrust(t, root, "linux", [32]byte{2}); err != nil {
		t.Fatal(err)
	}
	input, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	defer func() { _ = input.Close() }()
	flagsBefore, err := unix.FcntlInt(input.Fd(), unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "listen", "--root", root, "--peer", "linux", "--stdio", "--timeout", "100ms")
	cmd.Stdin = input
	started := time.Now()
	err = cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("listen process exceeded test context: %v", ctx.Err())
	}
	flagsAfter, flagErr := unix.FcntlInt(input.Fd(), unix.F_GETFL, 0)
	if flagErr != nil {
		t.Fatal(flagErr)
	}
	if flagsAfter != flagsBefore {
		t.Fatalf("caller stdin flags changed from %#x to %#x", flagsBefore, flagsAfter)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 4 {
		t.Fatalf("listen process = %v, want exit 4", err)
	}
	if status, ok := exit.Sys().(syscall.WaitStatus); !ok || status.ExitStatus() != 4 {
		t.Fatalf("listen wait status = %v", exit.Sys())
	}
	if time.Since(started) > 3*time.Second {
		t.Fatal("half-open inherited stdin did not time out")
	}
	released, err := acquireExchangeLock(root, "linux")
	if err != nil {
		t.Fatalf("exchange lock remained held: %v", err)
	}
	released.Close()
}
