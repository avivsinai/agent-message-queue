//go:build unix

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
)

// A descendant that leaves the process group and holds the stdout pipe
// must not stretch the exchange past its timeout: on platforms without
// process groups the ctx-cancel goroutine closes the pipes, and on unix
// the group kill plus the pipe close bound the wait. Regression for the
// removal of the cancel goroutine (keep-it condition from the review).
func TestDialTimeoutBoundsStdoutHolderOutsideTheGroup(t *testing.T) {
	root := newBridgeRoot(t, "local")
	writeHostID(t, root, "mac")
	if err := bridge.WriteIdentity(root, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	if err := ensurePeerAndTrust(t, root, "linux", [32]byte{2}); err != nil {
		t.Fatal(err)
	}
	// The holder calls setsid, so the group kill cannot reach it, and it
	// inherits the stdout pipe. perl ships on darwin and linux CI.
	script := filepath.Join(t.TempDir(), "transport")
	body := `#!/bin/sh
perl -e 'use POSIX qw(setsid); setsid(); exec "sleep", "30"' &
exec sleep 30
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := bridge.DialConfig{Root: root, Peer: "linux", RemoteRoot: "/srv/amq", RemoteBin: "/bin/false",
		Argv: []string{script}, Path: os.Getenv("PATH"), Timeout: 500 * time.Millisecond, Interval: time.Second}
	started := time.Now()
	err := runDialExchange(root, "linux", cfg)
	if err == nil {
		t.Fatal("exchange with a stdout-holding descendant returned nil")
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("exchange returned after %s; the stdout holder outlived the timeout", elapsed)
	}
}
