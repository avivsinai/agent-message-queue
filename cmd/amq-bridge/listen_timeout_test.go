//go:build unix

package main

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

func TestListenIdleTimeoutReturnsAndReleasesExchange(t *testing.T) {
	root := newBridgeRoot(t, "local")
	ensureHostID(t, root, "mac")
	key := testHostKey("mac", "1")
	if err := bridge.WriteIdentity(root, key); err != nil {
		t.Fatal(err)
	}
	if err := ensurePeerAndTrust(t, root, "linux", [32]byte{2}); err != nil {
		t.Fatal(err)
	}
	input, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	defer func() { _ = input.Close() }()
	lock, err := acquireExchangeLock(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	done := make(chan error, 1)
	go func() {
		err := listenWithIdleTimeout(root, "linux", input, 100*time.Millisecond)
		lock.Close()
		done <- err
	}()
	var exit commandError
	select {
	case err := <-done:
		if !errors.As(err, &exit) || exit.code != 4 {
			t.Fatalf("listen error = %v, want exit 4", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("half-open listen did not time out")
	}
	if time.Since(started) > 3*time.Second {
		t.Fatal("idle timeout exceeded its bound")
	}
	released, err := acquireExchangeLock(root, "linux")
	if err != nil {
		t.Fatalf("exchange lock remained held: %v", err)
	}
	released.Close()
}

func ensurePeerAndTrust(t *testing.T, root, name string, xPublic [32]byte) error {
	t.Helper()
	host, err := xferv3.ParseHost(name)
	if err != nil {
		return err
	}
	peer, err := xferv3.NewPeer(host, nil, xPublic)
	if err != nil {
		return err
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		return err
	}
	ensureTrusted(t, root, name)
	return nil
}
