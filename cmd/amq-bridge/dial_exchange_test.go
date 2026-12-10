//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

func TestDialExchangeBetweenDistinctPinnedRoots(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "amq-bridge")
	build := exec.Command("go", "build", "-o", bin, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build bridge: %v\n%s", err, output)
	}
	mac := newBridgeRoot(t, "codex")
	linux := newBridgeRoot(t, "grok")
	ensureHostID(t, mac, "mac")
	ensureHostID(t, linux, "linux")
	macKey := testHostKey("mac", "1")
	linuxKey := testHostKey("linux", "1")
	if err := bridge.WriteIdentity(mac, macKey); err != nil {
		t.Fatal(err)
	}
	if err := bridge.WriteIdentity(linux, linuxKey); err != nil {
		t.Fatal(err)
	}
	pinTestExchangePeer(t, mac, "linux", linuxKey, "codex")
	pinTestExchangePeer(t, linux, "mac", macKey, "grok")
	transport := filepath.Join(dir, "transport")
	if err := os.WriteFile(transport, []byte("#!/bin/sh\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := bridge.DialConfig{Root: mac, Peer: "linux", RemoteRoot: linux, RemoteBin: bin,
		Argv: []string{transport}, Path: os.Getenv("PATH"), Timeout: 3 * time.Second, Interval: time.Second}
	if err := runDialExchange(mac, "linux", cfg, nil); err != nil {
		t.Fatalf("successful exchange: %v", err)
	}
}

func pinTestExchangePeer(t *testing.T, root, remote string, key bridge.HostKey, allow string) {
	t.Helper()
	ensureTrusted(t, root, remote)
	host, err := xferv3.ParseHost(remote)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := xferv3.ParseHandle(allow)
	if err != nil {
		t.Fatal(err)
	}
	static, err := xferv3.StaticFromSeed(key.Private.Seed())
	if err != nil {
		t.Fatal(err)
	}
	peer, err := xferv3.NewPeer(host, []xferv3.Handle{handle}, static.Public())
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
}
