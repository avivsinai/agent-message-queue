//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
)

// The transport's own failure passes through: a normal exit N keeps N, and
// a signal death maps to 128+N. Regression for the exchange collapsing
// every transport failure to exit 1.
func TestDialExchangePassesThroughTransportExitCode(t *testing.T) {
	root := newBridgeRoot(t, "local")
	writeHostID(t, root, "mac")
	if err := bridge.WriteIdentity(root, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	if err := ensurePeerAndTrust(t, root, "linux", [32]byte{2}); err != nil {
		t.Fatal(err)
	}
	testCases := []struct {
		name     string
		body     string
		wantCode int
	}{
		{name: "exit 7", body: "#!/bin/sh\nexit 7\n", wantCode: 7},
		{name: "killed by SIGTERM", body: "#!/bin/sh\nkill -TERM $$\n", wantCode: 128 + 15},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			script := filepath.Join(t.TempDir(), "transport")
			if err := os.WriteFile(script, []byte(tc.body), 0o700); err != nil {
				t.Fatal(err)
			}
			cfg := bridge.DialConfig{Root: root, Peer: "linux", RemoteRoot: "/srv/amq", RemoteBin: "/bin/false",
				Argv: []string{script}, Path: os.Getenv("PATH"), Timeout: 2 * time.Second, Interval: time.Second}
			err := runDialExchange(root, "linux", cfg)
			var ce commandError
			if !errors.As(err, &ce) || ce.code != tc.wantCode {
				t.Fatalf("error = %v (code %d), want commandError %d", err, ce.code, tc.wantCode)
			}
		})
	}
}

// The pairing remote command maps the same way.
func TestRunDialCommandPassesThroughRemoteExitCode(t *testing.T) {
	root := newBridgeRoot(t, "local")
	writeHostID(t, root, "mac")
	if err := bridge.WriteIdentity(root, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	if err := ensurePeerAndTrust(t, root, "linux", [32]byte{2}); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "transport")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncat >/dev/null\nexit 9\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := bridge.DialConfig{Root: root, Peer: "linux", RemoteRoot: "/srv/amq", RemoteBin: "/bin/false",
		Argv: []string{script}, Path: os.Getenv("PATH"), Timeout: 2 * time.Second, Interval: time.Second}
	_, err := runDialCommand(cfg, []string{"peer", "line", "--root", "/srv/amq"}, nil)
	var ce commandError
	if !errors.As(err, &ce) || ce.code != 9 {
		t.Fatalf("error = %v (code %d), want commandError 9", err, ce.code)
	}
}
