//go:build !windows

package zapwire_test

import (
	"context"
	"crypto/ed25519"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

// A7: the real companion serves Probe over pinned Noise, not an in-memory pipe.
// HOME mutation and the child process are intentional CI-only boundaries.
func TestRealCompanionProbe(t *testing.T) {
	if os.Getenv("CI") == "" {
		t.Skip("real child with isolated HOME runs in CI")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	// Go's CI HOME can be the test TempDir. Keep read-only module caches out
	// of that directory so TempDir cleanup never removes module content.
	cacheRoot, err := os.MkdirTemp("", "amq-zap-test-cache-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(cacheRoot) })
	for _, key := range []string{"GOCACHE", "GOMODCACHE"} {
		value := os.Getenv(key)
		if value == "" {
			t.Fatalf("%s must be configured in CI", key)
		}
		relative, err := filepath.Rel(home, value)
		if err != nil {
			t.Fatal(err)
		}
		if relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			t.Setenv(key, filepath.Join(cacheRoot, key))
		}
	}
	for _, key := range []string{"GOCACHE", "GOMODCACHE"} {
		if err := os.MkdirAll(os.Getenv(key), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	serverRoot := filepath.Join(home, "server")
	clientRoot := filepath.Join(home, "client")
	for _, root := range []string{serverRoot, clientRoot} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
	}
	writeIdentity := func(root, name string, seed byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bridge.HostIDPath(root), []byte(name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		key := ed25519.NewKeyFromSeed(bytesRepeat(seed))
		if err := bridge.WriteIdentity(root, bridge.HostKey{Generation: "1", Private: key}); err != nil {
			t.Fatal(err)
		}
	}
	writeIdentity(serverRoot, "server", 1)
	writeIdentity(clientRoot, "client", 2)
	serverStatic, err := xferv3.StaticFromSeed(bytesRepeat(1))
	if err != nil {
		t.Fatal(err)
	}
	clientStatic, err := xferv3.StaticFromSeed(bytesRepeat(2))
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		root, peer string
		public     [32]byte
	}{{serverRoot, "client", clientStatic.Public()}, {clientRoot, "server", serverStatic.Public()}} {
		host, err := xferv3.ParseHost(item.peer)
		if err != nil {
			t.Fatal(err)
		}
		peer, err := xferv3.NewPeer(host, nil, item.public)
		if err != nil {
			t.Fatal(err)
		}
		if err := xferv3.StorePeer(item.root, peer); err != nil {
			t.Fatal(err)
		}
	}
	control := filepath.Join(home, "control")
	if err := os.MkdirAll(control, 0o700); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(serverRoot)
	if err != nil {
		t.Fatal(err)
	}
	incarnation := strings.Repeat("a", 32)
	if err := zapslot.Add(zapslot.Slot{Version: 1, Env: "test", Root: serverRoot, RootIdentity: identity, Workspace: home, Control: control, PeerHostID: "client", Incarnation: incarnation, Created: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(serverRoot); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(home, "amq-zap")
	cmd := exec.Command("go", "build", "-o", binary, filepath.Join(moduleRoot(t), "cmd", "amq-zap"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build companion: %v: %s", err, output)
	}
	wrapper := filepath.Join(home, "dial-transport")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec \"$@\" 2>/dev/null\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	dial, err := bridge.NewDialConfig(clientRoot, "server", serverRoot, binary, []string{wrapper}, time.Minute, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.SaveDialConfig(dial); err != nil {
		t.Fatal(err)
	}
	if err := zapwire.DialConfigured(context.Background(), clientRoot, "server", func(ctx context.Context, peer zaptx.Peer) error {
		answer, err := peer.Probe(ctx, zaptx.Probe{Proto: zapwire.Protocol, Env: "test", SrcSlot: strings.Repeat("b", 32)})
		if err != nil {
			return err
		}
		if answer.DstSlotIncarnation != incarnation || !answer.DstSlotReserved || answer.Gate.State != "closed" {
			t.Fatalf("probe = %+v", answer)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := zapwire.DialConfigured(context.Background(), clientRoot, "server", func(ctx context.Context, peer zaptx.Peer) error {
		hello, err := peer.Hello(ctx, zaptx.Hello{Proto: zapwire.Protocol, Tx: strings.Repeat("1", 32), Env: "test", SrcSlot: strings.Repeat("b", 32), DstSlot: incarnation, Role: zaptx.Source, Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)})
		if err != nil {
			return err
		}
		if hello.Versions["zap_proto"] != "1" {
			t.Fatalf("hello = %+v", hello)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func bytesRepeat(value byte) []byte {
	out := make([]byte, ed25519.SeedSize)
	for i := range out {
		out[i] = value
	}
	return out
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate module root")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}
