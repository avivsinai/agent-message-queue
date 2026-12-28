//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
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
	for _, service := range []linkipc.Service{linkipc.Mail, linkipc.Who} {
		b, err := provider.Binding(service, peer.String())
		if err != nil {
			t.Fatal(err)
		}
		if err := provider.Check(t.Context(), b); err != nil {
			t.Fatal(err)
		}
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

// Review reproduced two simultaneous sends retrying in lockstep for 330 s.
// The companion reports a remote lock collision as unavailable.
func TestLinkRetriesInsideBackoffWindow(t *testing.T) {
	provider, _ := configuredLink(t)
	s := newLinkDialer(provider)
	defer s.close()
	rng := rand.New(rand.NewPCG(1, 2))
	if s.retryDelay != nil {
		s.retryDelay = func(limit time.Duration) time.Duration { return time.Duration(rng.Int64N(int64(limit))) }
	}
	now := time.Unix(100, 0)
	s.now = func() time.Time { return now }
	s.dial = func(context.Context, string, string, bridge.DialConfig) error { return linkipc.RefusalUnavailable }
	peer := s.peers["east"]
	peer.pullAt = now
	s.tick(now)
	s.wg.Wait()
	if delay := peer.retryAt.Sub(now); delay < 0 || delay >= time.Second {
		t.Fatalf("first retry after %v, want a delay inside [0, 1s)", delay)
	}
}

// Review found that replacing a queue at the same path left a link
// that neither the new nor the old queue could remove.
func TestLinkRecreatedRootCanUnlink(t *testing.T) {
	provider, peer := configuredLink(t)
	if err := os.Rename(provider.Path, filepath.Join(t.TempDir(), "old")); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureRootDirs(provider.Path); err != nil {
		t.Fatal(err)
	}
	replacement, err := link.Resolve(provider.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := replacement.Configure(t.Context(), peer, "", "", false); err != nil {
		t.Fatal(err)
	}
	if len(provider.Bindings(linkipc.Mail))+len(provider.Bindings(linkipc.Who)) != 0 {
		t.Fatal("replaced root still has linked services")
	}
}

// A missing companion during a bridge refresh stopped the courier before
// it could watch for repairs. Stop at the real watch loop's first action.
func TestLinkCourierEntersWatchWithoutCompanion(t *testing.T) {
	provider, _ := configuredLink(t)
	t.Setenv("PATH", t.TempDir())
	store, watcher := startUpFromStore, newUpWatcher
	t.Cleanup(func() { startUpFromStore, newUpWatcher = store, watcher })
	startUpFromStore = func(string) error { return nil }
	watching := errors.New("entered watch loop")
	newUpWatcher = func() (*upWatcher, error) { return nil, watching }
	if err := runUp([]string{"--link", "--root", provider.Path}); !errors.Is(err, watching) {
		t.Fatalf("courier exited before watching for repairs: %v", err)
	}
}

// Review found that removing one pairing stopped delivery to every peer
// on the next start. The stale binding must identify its own repair.
func TestLinkSchedulesHealthyPeerAfterRevocation(t *testing.T) {
	provider, _ := configuredLink(t)
	pinTestExchangePeer(t, provider.Path, "north", testHostKey("north", defaultKeyGeneration), "asker")
	north, err := xferv3.ParseHost("north")
	if err != nil {
		t.Fatal(err)
	}
	const northID = "12D3KooW9pP4Seg3kZYhySpuVjn1RPdQBsUFZKiFxGMGQN5MeL6B"
	if err := provider.Configure(t.Context(), north, "example", northID, true); err != nil {
		t.Fatal(err)
	}
	if err := runPeerRemove([]string{"--root", provider.Path, "--host", "north", "--confirm-host", "north"}); err != nil {
		t.Fatal(err)
	}
	s := newLinkDialer(provider)
	defer s.close()
	if len(s.peers) != 1 || s.peers["east"] == nil || !strings.Contains(s.lastRefusals["north"], "dial unlink --root") {
		t.Fatalf("scheduled %v, refusals %v", s.peers, s.lastRefusals)
	}
}
