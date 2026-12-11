//go:build unix

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
)

func TestScheduledDialUsesPeerExchangeLock(t *testing.T) {
	root := newBridgeRoot(t, "codex")
	writeHostID(t, root, "mac")
	if err := bridge.WriteIdentity(root, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	pinTestExchangePeer(t, root, "linux", testHostKey("linux", "1"), "codex")
	lock, err := acquireExchangeLock(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	cfg := bridge.DialConfig{Timeout: time.Second}
	if err := runScheduledDialExchange(context.Background(), root, "linux", cfg); !errors.Is(err, errExchangeBusy) {
		lock.Close()
		t.Fatalf("scheduled dial with held lock = %v, want exchange busy", err)
	}
	lock.Close()
	startedPath := filepath.Join(root, "started")
	transport := filepath.Join(root, "transport")
	if err := os.WriteFile(transport, []byte("#!/bin/sh\necho started > "+startedPath+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg.Argv = []string{transport}
	cfg.Path = os.Getenv("PATH")
	cfg.RemoteRoot = root
	cfg.RemoteBin = "/missing/amq-bridge"
	err = runScheduledDialExchange(context.Background(), root, "linux", cfg)
	deadline := time.Now().Add(time.Second)
	for {
		if _, statErr := os.Stat(startedPath); statErr == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("scheduled dial did not proceed after lock release: %v", err)
		}
		time.Sleep(time.Millisecond)
	}

}
