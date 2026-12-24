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

// A descendant that leaves the process group and holds the stderr pipe must
// not stretch the exchange past its timeout: the shared waiter closes the
// stderr read end so the copy goroutine finishes. Regression for the shared
// waiter losing the stderr close.
func TestDialTimeoutBoundsStderrHolderOutsideTheGroup(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "transport")
	pidPath := filepath.Join(dir, "pid")
	// The holder calls setsid, so the group kill cannot reach it: only the
	// stderr close bounds the wait. Publish its pid atomically after setsid;
	// the transport then waits until the holder is ready. Regression for run
	// 49035913340, where the exchange timed out before the helper wrote its
	// pid. Perl ships on darwin and linux CI.
	body := `#!/bin/sh
perl -e 'use POSIX qw(setsid); setsid(); my $tmp = "$ENV{FAKE_PID}.$$"; open my $f, ">", $tmp or die $!; print $f $$; close $f or die $!; rename $tmp, $ENV{FAKE_PID} or die $!; exec "sleep", "30"' &
n=0; while [ "$n" -lt 2000 ] && [ ! -s "$FAKE_PID" ]; do sleep 0.01; n=$((n+1)); done
exec sleep 30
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
		Argv: []string{script}, Path: os.Getenv("PATH"), Timeout: 2 * time.Second, Interval: time.Second}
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
