//go:build unix

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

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
	cmd := exec.Command(bin, "listen", "--root", root, "--peer", "linux", "--stdio", "--timeout", "100ms")
	cmd.Stdin = input
	started := time.Now()
	err = cmd.Run()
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
