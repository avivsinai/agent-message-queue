//go:build unix

package main

import (
	"context"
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

func TestRunDialExchangeContextCancellationKillsTransport(t *testing.T) {
	root := t.TempDir()
	writeHostID(t, root, "mac")
	if err := bridge.WriteIdentity(root, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	pinTestExchangePeer(t, root, "linux", testHostKey("linux", "1"), "codex")
	startedPath := filepath.Join(root, "started")
	sleepPidPath := filepath.Join(root, "sleep-pid")
	transport := filepath.Join(root, "transport")
	// The transport backgrounds a sleep and records its pid: the bead's
	// regression is a dial descendant that outlives the exchange.
	script := "#!/bin/sh\nsleep 30 &\necho $! > " + sleepPidPath + "\necho started > " + startedPath + "\nwait $!\n"
	if err := os.WriteFile(transport, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runDialExchangeContext(ctx, root, "linux", bridge.DialConfig{
			Argv: []string{transport}, Path: os.Getenv("PATH"), RemoteRoot: root,
			RemoteBin: "/missing/amq-bridge", Timeout: time.Minute,
		})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, err := os.ReadFile(sleepPidPath)
		if err == nil {
			if pid, parseErr := strconv.Atoi(strings.TrimSpace(string(raw))); parseErr == nil && pid > 0 {
				break
			}
		}
		if time.Now().After(deadline) {
			select {
			case err := <-done:
				t.Fatalf("transport did not start: %v", err)
			default:
				t.Fatal("transport did not start")
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled dial returned success")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("dial child outlived context cancellation")
	}
	// The sleep descendant must be gone once the exchange returns.
	sleepPid, err := os.ReadFile(sleepPidPath)
	if err != nil {
		t.Fatalf("transport did not record the sleep pid: %v", err)
	}
	pid := atoi(t, sleepPid)
	deadline = time.Now().Add(2 * time.Second)
	for {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("sleep descendant %d survived the canceled exchange", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func atoi(t *testing.T, raw []byte) int {
	t.Helper()
	n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("bad pid %q: %v", raw, err)
	}
	return n
}
