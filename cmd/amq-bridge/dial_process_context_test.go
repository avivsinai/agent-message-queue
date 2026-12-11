//go:build unix

package main

import (
	"context"
	"os"
	"path/filepath"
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
	transport := filepath.Join(root, "transport")
	script := "#!/bin/sh\necho started > " + startedPath + "\nsleep 30\n"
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
	deadline := time.Now().Add(time.Second)
	for {
		if _, err := os.Stat(startedPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			select {
			case err := <-done:
				t.Fatalf("transport did not start: %v", err)
			default:
				t.Fatal("transport did not start")
			}
		}
		time.Sleep(time.Millisecond)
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
}
