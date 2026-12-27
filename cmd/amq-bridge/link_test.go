//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

// The operator can add and remove both services on a paired host without
// ever configuring a command transport. A running scheduler sees both edits.
func TestLinkSchedulesPairedPeerWithoutDialRecord(t *testing.T) {
	provider, peer := configuredLink(t)
	scheduler := newLinkDialer(provider)
	defer scheduler.close()
	who, err := provider.Binding(linkipc.Who, "east")
	if err != nil || who.Scope != "example" || who.Peer != testTransportID || scheduler.peers["east"] == nil {
		t.Fatalf("linked peer missing from lookup or scheduler: %v", err)
	}
	if err := provider.Configure(t.Context(), peer, "", "", false); err != nil {
		t.Fatal(err)
	}
	scheduler.rescan()
	if scheduler.hasPeers() || len(provider.Bindings(linkipc.Who)) != 0 {
		t.Fatal("unlinked peer still advertised")
	}
}

// A damaged record for an unlinked peer kept the scheduler from even
// trying a healthy link after startup.
func TestLinkSchedulesOnlyFromItsOwnBindings(t *testing.T) {
	provider, _ := configuredLink(t)
	broken := filepath.Join(provider.Path, "bridge", "peers", "unrelated.json")
	if err := os.WriteFile(broken, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	scheduler := newLinkDialer(provider)
	defer scheduler.close()
	if len(scheduler.peers) != 1 || scheduler.peers["east"] == nil {
		t.Fatal("the valid east link did not get its own schedule")
	}
}

// A concurrent pairing update held dial link beyond its setup deadline.
func TestLinkSetupDeadlineIncludesPairingLock(t *testing.T) {
	local, peer := pairedLinkRoot(t)
	synctest.Test(t, func(t *testing.T) {
		done := make(chan error, 1)
		err := xferv3.WithPairingWrite(local.Path, peer, func() error {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			go func() { done <- local.Configure(ctx, peer, "example", testTransportID, true) }()
			<-ctx.Done()
			synctest.Wait()
			if len(done) == 0 {
				t.Error("setup still waits for the pairing lock after its deadline")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("setup returned %v", err)
		}
	})
}

const testTransportID = "12D3KooW9pP4Seg3kZYhySpuVjn1RPdQBsUFZKiFxGMGQN5MeL6A"

func configuredLink(t *testing.T) (*link.Provider, xferv3.Host) {
	t.Helper()
	local, peer := pairedLinkRoot(t)
	if err := local.Configure(t.Context(), peer, "example", testTransportID, true); err != nil {
		t.Fatal(err)
	}
	provider, err := link.New(local.Path, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	if err := checkLinks(provider); err != nil {
		t.Fatal(err)
	}
	return provider, peer
}

func pairedLinkRoot(t *testing.T) (link.Root, xferv3.Host) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	root := newBridgeRoot(t, "asker")
	writeHostID(t, root, "west")
	if err := bridge.WriteIdentity(root, testHostKey("west", defaultKeyGeneration)); err != nil {
		t.Fatal(err)
	}
	pinTestExchangePeer(t, root, "east", testHostKey("east", defaultKeyGeneration), "asker")
	peer, err := xferv3.ParseHost("east")
	if err != nil {
		t.Fatal(err)
	}
	local, err := link.Resolve(root)
	if err != nil {
		t.Fatal(err)
	}
	return local, peer
}
