//go:build unix

package main

import (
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

// A descendant that leaves the process group and holds the stderr pipe must
// not stretch the exchange past its timeout: the shared waiter closes the
// stderr read end so the copy goroutine finishes. Regression for the shared
// waiter losing the stderr close.
func TestDialTimeoutBoundsStderrHolderOutsideTheGroup(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "transport")
	pidPath := filepath.Join(dir, "pid")
	// The holder calls setsid, so the group kill cannot reach it: only the
	// stderr close bounds the wait. Start it synchronously so the timeout
	// cannot race helper startup. Regression for run 49035913340, where the
	// exchange returned correctly before the asynchronous helper wrote its
	// pid. Perl ships on darwin and linux CI.
	holder := exec.Command("perl", "-e", `use POSIX qw(setsid); open my $f, ">", $ENV{FAKE_PID}; print $f $$; close $f; setsid(); exec "sleep", "30"`)
	holder.Stderr = os.Stderr
	t.Setenv("FAKE_PID", pidPath)
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = holder.Process.Kill()
		_, _ = holder.Process.Wait()
	}()
	for {
		if raw, err := os.ReadFile(pidPath); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	body := "#!/bin/sh\nexec sleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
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
	if err == nil {
		t.Fatal("exchange with a stderr-holding descendant returned nil")
	}
	if time.Since(started) > 3*time.Second {
		t.Fatalf("exchange returned after %s; the stderr holder outlived the timeout", time.Since(started))
	}
	if !strings.Contains(err.Error(), "timed out") && !errors.Is(err, errDialTimeout) {
		var ce commandError
		if !errors.As(err, &ce) || ce.code != 4 {
			t.Fatalf("exchange error = %v, want the timeout error", err)
		}
	}
	raw, readErr := os.ReadFile(pidPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	pid, convErr := strconv.Atoi(strings.TrimSpace(string(raw)))
	if convErr != nil {
		t.Fatal(convErr)
	}
	// The holder left the group; clean it up so the test leaves nothing
	// behind.
	_ = syscall.Kill(pid, syscall.SIGKILL)
}
