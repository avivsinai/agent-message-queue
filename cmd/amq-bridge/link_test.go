//go:build darwin || linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
)

// The operator can add and remove both services on a paired host without
// ever configuring a command transport. A running scheduler sees both edits.
func TestLinkSchedulesPairedPeerWithoutDialRecord(t *testing.T) {
	provider, peer := configuredLink(t)
	scheduler := newLinkDialer(provider)
	defer scheduler.close()
	who, err := provider.Binding(linkipc.Who, "east")
	if err != nil || who.Scope != "example" || who.TransportID != testTransportID || scheduler.peers["east"] == nil {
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

// A second project on the same two computers must not replace the first
// binding or depend on it when the first project is unlinked.
func TestLinkProjectsShareOnePeer(t *testing.T) {
	first, peer := configuredLink(t)
	other, _ := pairedLinkRoot(t)
	if err := other.Configure(t.Context(), peer, "second", testTransportID, true); err != nil {
		t.Fatal(err)
	}
	second, err := link.New(other.Path, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	check := func(p *link.Provider, project string) {
		t.Helper()
		for _, service := range []linkipc.Service{linkipc.Mail, linkipc.Who} {
			b, err := p.Binding(service, peer.String())
			if err != nil || b.Scope != project || b.RootID != p.ID || b.TransportID != testTransportID {
				t.Fatalf("%s in %s: scope %q, root %q, err %v", service, project, b.Scope, b.RootID, err)
			}
		}
	}
	check(first, "example")
	check(second, "second")
	if err := first.Configure(t.Context(), peer, "", "", false); err != nil {
		t.Fatal(err)
	}
	if len(first.Bindings(linkipc.Mail)) != 0 {
		t.Fatal("the first queue is still linked")
	}
	check(second, "second")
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

	// Review found an alias of a healthy queue made a malformed map
	// fatal before the courier could warn and wait for a correction.
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(provider.Path, alias); err != nil {
		t.Fatal(err)
	}
	dir, err := linkipc.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bindings.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var warning error
	courier, err := link.NewCourier(alias, func(err error) { warning = err })
	if err != nil || courier.Path != provider.Path || warning == nil || !strings.Contains(warning.Error(), "bindings.json") {
		t.Fatalf("courier via alias: %v, warning: %v", err, warning)
	}
}

// A concurrent pairing update held link add beyond its setup deadline.
func TestLinkSetupDeadlineIncludesPairingLock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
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
	t.Setenv("HOME", t.TempDir())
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
	// Review found that following a replacement symlink hid the binding
	// at the name the operator gave the courier.
	target, _ := pairedLinkRoot(t)
	if err := os.Symlink(target.Path, provider.Path); err != nil {
		t.Fatal(err)
	}
	checkCourierRepair(t, provider, provider.Path)
	// Review found the printed command failed while the link still stood
	// at the recorded name. Explain the prerequisite before the command.
	if err := provider.VerifyRoot(); err == nil || !strings.Contains(err.Error(), "move the symlink aside first, then run amq-bridge") {
		t.Errorf("missing first step for replacement symlink: %v", err)
	}
	if err := os.Remove(provider.Path); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureRootDirs(provider.Path); err != nil {
		t.Fatal(err)
	}
	// Review found both startup and the running courier suggested a restart
	// that failed on the replacement's missing host key.
	checkCourierRepair(t, provider, provider.Path)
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

// Review found that a restart, which can mount the volume of a queue under
// another device number, made each link read as one to a replaced queue.
func TestLinkSurvivesRemount(t *testing.T) {
	provider, peer := configuredLink(t)
	recordOtherDevice(t, provider.ID, provider.ID)
	courier, err := link.NewCourier(provider.Path, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	if err := courier.Configure(t.Context(), peer, "example", testTransportID, true); err != nil {
		t.Errorf("repeated link add: %v", err)
	}
	s := newLinkDialer(courier)
	defer s.close()
	// The companion reaches the service sockets by the recorded identity.
	for _, service := range []linkipc.Service{linkipc.Mail, linkipc.Who} {
		b, err := courier.Binding(service, "east")
		if err != nil || b.RootID != courier.ID {
			t.Errorf("%s binding names %q, the courier listens for %q: %v", service, b.RootID, courier.ID, err)
		}
	}
}

// Review found a queue refused as moved when a link named an absent volume
// that held a queue with the same file number.
func TestLinkOfAbsentVolumeIsNotThisQueue(t *testing.T) {
	absent, peer := configuredLink(t)
	other, _ := pairedLinkRoot(t)
	recordOtherDevice(t, absent.ID, other.ID)
	if err := os.RemoveAll(absent.Path); err != nil {
		t.Fatal(err)
	}
	if err := other.Configure(t.Context(), peer, "second", testTransportID, true); err != nil {
		t.Fatal(err)
	}
}

// recordOtherDevice replaces a recorded root identity with id as it reads
// on a volume that has another device number.
func recordOtherDevice(t *testing.T, recorded, id string) {
	t.Helper()
	dir, err := linkipc.Dir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bindings.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Split(id, ":")
	token[2] += "0" // the device number
	data = []byte(strings.ReplaceAll(string(data), recorded, strings.Join(token, ":")))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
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

// Review found that changing to --link silently stopped command-only
// deliveries, also for a command saved through a symlink to the queue. A
// refusal at the start was no remedy: the start after an unattended upgrade
// then stopped the linked hosts too, and a damaged bindings file made a
// linked host look unlinked.
func TestLinkCourierNamesCommandOnlyHostsAndServesTheRest(t *testing.T) {
	provider, _ := configuredLink(t)
	alias := filepath.Join(t.TempDir(), "queue link")
	if err := os.Symlink(provider.Path, alias); err != nil {
		t.Fatal(err)
	}
	for name, root := range map[string]string{"east": provider.Path, "north": provider.Path, "south": alias} {
		if name != "east" {
			pinTestExchangePeer(t, provider.Path, name, testHostKey(name, defaultKeyGeneration), "asker")
		}
		if _, err := bridge.SaveDialConfig(bridge.DialConfig{
			Root: root, Peer: name, RemoteRoot: "/srv/amq", RemoteBin: "/bin/amq-bridge",
			Argv: []string{"/bin/false"}, Timeout: time.Second, Interval: time.Hour,
		}); err != nil {
			t.Fatal(err)
		}
	}
	bindings := filepath.Join(os.Getenv("HOME"), ".amq", "link", "bindings.json")
	good, err := os.ReadFile(bindings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bindings, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	courier, err := link.NewCourier(provider.Path, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	s := newLinkDialer(courier)
	defer s.close()
	var logs []string
	s.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	s.rescan()
	if notes := strings.Join(logs, "\n"); strings.Contains(notes, "dial clear") {
		t.Fatalf("damaged bindings file read as missing links: %q", notes)
	}
	if err := os.WriteFile(bindings, good, 0o600); err != nil {
		t.Fatal(err)
	}
	// A damaged south peer must not hide the independent north warning.
	southPeer := filepath.Join(provider.Path, "bridge", "peers", "south.json")
	goodSouth, err := os.ReadFile(southPeer)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(southPeer, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.rescan()
	s.rescan()
	notes := strings.Join(logs, "\n")
	northClear := "dial clear --root " + shellQuoteDialArg(provider.Path) + " --peer north"
	southClear := "dial clear --root " + shellQuoteDialArg(alias) + " --peer south"
	if strings.Count(notes, northClear) != 1 || strings.Contains(notes, southClear) || !strings.Contains(notes, "check saved command for south") {
		t.Errorf("damaged south peer hid or duplicated a healthy warning: %q", notes)
	}
	if err := os.WriteFile(southPeer, goodSouth, 0o600); err != nil {
		t.Fatal(err)
	}
	s.rescan()
	if err := os.WriteFile(southPeer, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.rescan()
	if err := os.WriteFile(southPeer, goodSouth, 0o600); err != nil {
		t.Fatal(err)
	}
	s.rescan()
	notes = strings.Join(logs, "\n")
	for _, clear := range []string{northClear, southClear} {
		if strings.Count(notes, clear) != 1 {
			t.Errorf("notes %q, want %q once", notes, clear)
		}
	}
	if strings.Contains(notes, "mail to east") || len(s.peers) != 1 || s.peers["east"] == nil {
		t.Errorf("peers %v, notes %q", s.peers, notes)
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
	// In review link add printed a pair number instead of the key's owner.
	err = provider.Configure(t.Context(), north, "example", testTransportID, true)
	if err == nil || !strings.Contains(err.Error(), "transport ID is already linked to east") ||
		!strings.Contains(err.Error(), "link remove --root "+hookfile.ShellQuote(provider.Path)+" --peer east") {
		t.Fatalf("transport key conflict: %v", err)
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
	if len(s.peers) != 1 || s.peers["east"] == nil || !strings.Contains(s.lastRefusals["north"], "link remove --root") {
		t.Fatalf("scheduled %v, refusals %v", s.peers, s.lastRefusals)
	}
}

// A relay outage left a question undelivered for 114 seconds. The retry
// clock must distinguish an idle pull from a transfer waiting for this peer.
func TestLinkMailShortensAnIdleBackoff(t *testing.T) {
	provider, _ := configuredLink(t)
	s := newLinkDialer(provider)
	defer s.close()
	now := time.Unix(100, 0)
	s.now = func() time.Time { return now }
	s.retryDelay = func(d time.Duration) time.Duration { return d - time.Nanosecond }
	s.dial = func(context.Context, string, string, bridge.DialConfig) error { return linkipc.RefusalUnavailable }
	peer := s.peers["east"]
	peer.pullAt, peer.backoff = now, time.Minute
	s.tick(now)
	s.wg.Wait()
	if delay := peer.retryAt.Sub(now); delay < time.Minute {
		t.Fatalf("idle peer retried after %v", delay)
	}

	handle, _ := xferv3.ParseHandle("asker")
	dest, _ := xferv3.ParseDest("east/claude")
	msg, _ := xferv3.ParseMessageID("question")
	thread, _ := xferv3.ParseThreadID("p2p/asker__claude")
	body := testMessage(t, msg.String(), thread.String(), handle.String(), "Ready?")
	rec, err := xferv3.NewRecord(provider.Host, handle, dest, msg, thread, body)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := xferv3.PutTx(provider.Path, testHostKey("west", defaultKeyGeneration).Private, rec, body); err != nil {
		t.Fatal(err)
	}

	s.txChanged("east")
	for attempt := 0; attempt < 2; attempt++ {
		now = now.Add(15 * time.Second)
		s.tick(now)
		s.wg.Wait()
		if delay := peer.retryAt.Sub(now); delay <= 0 || delay > 15*time.Second {
			t.Fatalf("attempt %d with waiting mail: retry in %v", attempt+1, delay)
		}
	}
	s.dial = func(context.Context, string, string, bridge.DialConfig) error {
		s.txChanged("east") // a new send during the successful exchange
		return nil
	}
	now = peer.retryAt
	s.tick(now)
	s.wg.Wait()
	if peer.backoff != 0 || !peer.retryAt.IsZero() || !peer.txAt.Equal(now) {
		t.Fatalf("success at %v left backoff %v, retry %v, send %v", now, peer.backoff, peer.retryAt, peer.txAt)
	}

	// Review found an answer waiting for the 30 s pull when an incoming
	// round held the exchange lock and then cleared the only retry.
	attempts := 0
	s.dial = func(context.Context, string, string, bridge.DialConfig) error {
		attempts++
		return errExchangeBusy
	}
	s.tick(now)
	s.wg.Wait()
	s.receivedMail("east")
	now = now.Add(time.Second)
	s.tick(now)
	s.wg.Wait()
	if attempts != 2 {
		t.Fatalf("busy send and retry within 1s: got %d attempts, want 2", attempts)
	}

	// Review saw remote busy replies retried twice a second for the
	// whole outage. Keep code 7 separate from an unavailable link.
	s.receivedMail("east")
	var logs []string
	s.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	s.dial = func(context.Context, string, string, bridge.DialConfig) error { return linkipc.RefusalBusy }
	for _, limit := range []time.Duration{1, 2, 4, 5, 5} {
		s.tick(now)
		s.wg.Wait()
		if delay := peer.retryAt.Sub(now); peer.backoff != 0 || delay <= limit*time.Second-time.Millisecond || delay > limit*time.Second {
			t.Fatalf("busy retry after %s, want near %ds with no failure backoff, got %s", delay, limit, peer.backoff)
		}
		now = peer.retryAt
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "east") || !strings.Contains(logs[0], "busy") {
		t.Fatalf("busy notices: %v", logs)
	}
}

func checkCourierRepair(t *testing.T, p *link.Provider, path string) {
	t.Helper()
	_, start := link.NewCourier(path, nil)
	for _, err := range []error{start, p.VerifyRoot()} {
		if err == nil || !strings.Contains(err.Error(), "amq-bridge link remove --root "+hookfile.ShellQuote(p.Path)+" --peer east") {
			t.Errorf("stale queue repair: %v", err)
		}
	}
}

// In review link add saved an unusable binding when the socket name
// exceeded the local limit. Check the path before any installation work.
func TestLinkRefusesLongSocketPath(t *testing.T) {
	home := filepath.Join(t.TempDir(), strings.Repeat("x", 110))
	t.Setenv("HOME", home)
	err := runLink([]string{"add", "--root", t.TempDir(), "--peer", "east", "--transport-id", testTransportID, "--project", "example"})
	if err == nil || !strings.Contains(err.Error(), "link socket path") {
		t.Fatalf("long socket path: %v", err)
	}
	if _, err := os.Lstat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("link created state before checking socket path: %v", err)
	}
}

// After a move, review found no command that removed the old binding.
func TestLinkUnlinksMovedQueue(t *testing.T) {
	provider, peer := configuredLink(t)
	// Review found that another spelling of the same live directory
	// suggested removing the working binding. Use a portable second name.
	alias := provider.Root
	alias.Path += "/."
	table, err := linkipc.ReadBindings()
	if err != nil {
		t.Fatal(err)
	}
	if err := alias.CheckBindings(table); err == nil || strings.Contains(err.Error(), "link remove") ||
		!strings.Contains(err.Error(), "--root "+hookfile.ShellQuote(provider.Path)) {
		t.Errorf("same directory: %v", err)
	}
	path := filepath.Join(t.TempDir(), "moved queue")
	if err := os.Rename(provider.Path, path); err != nil {
		t.Fatal(err)
	}
	moved, err := link.Resolve(path)
	if err != nil {
		t.Fatal(err)
	}
	_, startErr := link.NewCourier(path, nil)
	_, setupErr := inspectSetupState(moved.Path)
	for _, err := range []error{startErr, setupErr} {
		if err == nil || !strings.Contains(err.Error(), "link remove --root "+shellQuoteDialArg(moved.Path)+" --peer east") {
			t.Errorf("moved queue at startup or setup: %v", err)
		}
	}
	err = moved.Configure(t.Context(), peer, "example", testTransportID, true)
	if err == nil || !strings.Contains(err.Error(), provider.Path) || !strings.Contains(err.Error(), "link remove --root "+shellQuoteDialArg(moved.Path)+" --peer east") {
		t.Errorf("moved queue repair: %v", err)
	}
	if err := moved.Configure(t.Context(), peer, "", "", false); err != nil {
		t.Fatal(err)
	}
	if err := moved.Configure(t.Context(), peer, "example", testTransportID, true); err != nil {
		t.Fatal(err)
	}
}

// Review found that the printed unlink command needed the deleted queue,
// so its old link blocked setup in the replacement queue.
func TestLinkUnlinksDeletedQueue(t *testing.T) {
	old, peer := configuredLink(t)
	replacement, _ := pairedLinkRoot(t)
	if err := os.RemoveAll(old.Path); err != nil {
		t.Fatal(err)
	}
	checkCourierRepair(t, old, old.Path)
	err := replacement.Configure(t.Context(), peer, "example", testTransportID, true)
	if err == nil || !strings.Contains(err.Error(), "link remove --root "+hookfile.ShellQuote(old.Path)+" --peer east") {
		t.Errorf("deleted queue repair: %v", err)
	}
	if err := runLink([]string{"remove", "--root", old.Path, "--peer", "east"}); err != nil {
		t.Fatal(err)
	}
	if err := replacement.Configure(t.Context(), peer, "example", testTransportID, true); err != nil {
		t.Fatal(err)
	}
}

// In review unlink reported success but a slot still pinned the old root
// and key. Leave all grants intact and say which one must be removed first.
func TestLinkUnlinkExplainsSharedSlot(t *testing.T) {
	provider, peer := configuredLink(t)
	dir, err := linkipc.Dir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bindings.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Version int              `json:"version"`
		Pairs   []map[string]any `json:"pairs"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	file.Pairs[0]["services"] = []string{"mail", "who", "zap"}
	file.Pairs[0]["slot"] = linkipc.Slot{Name: "demo", Incarnation: "one"}
	data, err = json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	err = provider.Configure(t.Context(), peer, "", "", false)
	if err == nil || !strings.Contains(err.Error(), "zap") || !strings.Contains(err.Error(), "demo") || strings.Contains(err.Error(), "link remove") {
		t.Fatalf("shared binding refusal: %v", err)
	}
	for _, service := range linkipc.Services() {
		if len(provider.Bindings(service)) != 1 {
			t.Fatalf("lost %s binding", service)
		}
	}
}
