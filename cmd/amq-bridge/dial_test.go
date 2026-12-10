package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	lockpkg "github.com/avivsinai/agent-message-queue/internal/lock"
)

func TestDialSetShowClearAndExchangeBusy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := newBridgeRoot(t, "local")
	host, err := xferv3.ParseHost("linux")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := xferv3.NewPeer(host, nil, [32]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "transport")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := runBridge([]string{"dial", "set", "--root", root, "--peer", "linux", "--remote-root", "/srv/amq", "--remote-bin", "/opt/amq/amq-bridge", "--timeout", "2s", "--interval", "5s", "--", bin, "pod", "--"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := bridge.LoadDialConfig(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Timeout != 2*time.Second || cfg.Interval != 5*time.Second || strings.Join(cfg.Argv, " ") != bin+" pod --" {
		t.Fatalf("stored dial = %+v", cfg)
	}
	if err := runBridge([]string{"dial", "show", "--root", root, "--peer", "linux"}); err != nil {
		t.Fatal(err)
	}
	var exit exitError
	held, err := acquireExchangeLock(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	if lockpkg.AdvisoryLockAvailable() {
		second, err := acquireExchangeLock(root, "linux")
		if second != nil || !errors.Is(err, errExchangeBusy) {
			t.Fatalf("second exchange = %+v, %v", held, err)
		}
		err = runBridge([]string{"listen", "--root", root, "--peer", "linux", "--stdio", "--timeout", "1s"})
		if !errors.As(err, &exit) || exit.code != 1 {
			t.Fatalf("busy CLI error = %v, want exit 1", err)
		}
	}
	held.Close()
	released, err := acquireExchangeLock(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	released.Close()
	if err := runBridge([]string{"dial", "clear", "--root", root, "--peer", "linux"}); err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.LoadDialConfig(root, "linux"); !errors.Is(err, bridge.ErrDialNotConfigured) {
		t.Fatalf("clear = %v", err)
	}
	err = runBridge([]string{"sync", "--root", root, "--peer", "linux", "--dial"})
	if !errors.As(err, &exit) || exit.code != 3 {
		t.Fatalf("missing dial = %v, want exit 3", err)
	}
}
