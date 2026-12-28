//go:build darwin || linux

package main

import (
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

func setupOffers(t *testing.T) (setupPeer, setupPeer) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	side := func(host, handle, id, address string) (setupChoices, setupLocal, string) {
		t.Helper()
		root := newBridgeRoot(t, handle)
		writeHostID(t, root, host)
		if err := bridge.WriteIdentity(root, testHostKey(host, "1")); err != nil {
			t.Fatal(err)
		}
		state, err := inspectSetupState(root)
		if err != nil {
			t.Fatal(err)
		}
		l := setupLocal{setupState: state, transport: id}
		c := setupChoices{host: host, project: "example", allow: handle, public: []string{address}, routes: linkipc.Routes{Version: 1, Listen: []string{address}}}
		text, err := c.offer(l).encode()
		if err != nil {
			t.Fatal(err)
		}
		return c, l, text
	}
	west, w, wLine := side("west", "asker", "12D3KooWQwz1ySFdZZeEBvy2jPBS4PbWdT2jfGgRDStaT3e7Sb6g", "127.0.0.1:4201")
	east, e, eLine := side("east", "hosted", testTransportID, "127.0.0.1:4202")
	// Use the same deterministic Ed25519 identity as the public west ID.
	dir, err := linkipc.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(testHostKey("west-transport", "1").Private)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, linkipc.IdentityName), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600); err != nil {
		t.Fatal(err)
	}
	w.stamp, err = inspectTransport()
	if err != nil {
		t.Fatal(err)
	}
	toEast, err := west.pair(w, eLine)
	if err != nil {
		t.Fatal(err)
	}
	toWest, err := east.pair(e, wLine)
	if err != nil {
		t.Fatal(err)
	}
	return toEast, toWest
}

// In review the printed courier refused to start on a queue with local
// mail. Pairing both services must also make that first start possible.
func TestLinkSetupConfirmsBothOffers(t *testing.T) {
	toEast, toWest := setupOffers(t)
	w, e := toEast.local, toWest.local
	west, east := toEast.choices, toWest.choices
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(w.root.Path, "asker"), "local.md"), []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if len(toEast.fingerprint) != xferv3.FingerprintLen || toEast.fingerprint != toWest.fingerprint {
		t.Fatal("comparison differs across the two terminals")
	}
	if err := toEast.apply(); err != nil {
		t.Fatal(err)
	}
	if err := xferv3.CheckEmptyLedger(w.root.Path, false); err != nil {
		t.Fatalf("first courier start after setup: %v", err)
	}
	pinned, err := xferv3.LoadPairing(w.root.Path, toEast.line.Host)
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Digest != toEast.line.Digest() || len(pinned.AllowIn) != 1 || pinned.AllowIn[0].String() != "asker" {
		t.Fatal("wrong pairing or incoming recipients")
	}
	table, err := linkipc.ReadBindings()
	if err != nil {
		t.Fatal(err)
	}
	for _, service := range []linkipc.Service{linkipc.Mail, linkipc.Who} {
		b, ok := table.Find(service, w.root.Path, "east")
		if !ok || b.TransportID != e.transport || b.Scope != "example" || b.RootID != w.root.ID || b.Pairing != hex.EncodeToString(pinned.Digest[:]) {
			t.Fatalf("wrong %s binding", service)
		}
	}
	data, err := linkipc.ReadPrivate(linkipc.SettingsName, linkipc.MaxSettings)
	if err != nil {
		t.Fatal(err)
	}
	var routes linkipc.Routes
	if err := linkipc.DecodeStrict(data, &routes); err != nil {
		t.Fatal(err)
	}
	// Review found a later listener change still proposed the old default.
	if len(routes.Share) != 0 {
		t.Fatalf("saved the default listen addresses as an explicit override: %v", routes.Share)
	}
	if !slices.Equal(routes.Listen, west.routes.Listen) || !slices.Equal(routes.Direct[e.transport], east.public) {
		t.Fatal("wrong local listener or remote route")
	}
}

// Review found that a recipient edit looked like a changed identity.
// Only the approved set may change, even if a competing save wins first.
func TestLinkSetupRechecksRecipientsBeforeSaving(t *testing.T) {
	toEast, toWest := setupOffers(t)
	if err := toEast.apply(); err != nil {
		t.Fatal(err)
	}
	w := toEast.local
	if err := fsq.EnsureAgentDirs(w.root.Path, "other"); err != nil {
		t.Fatal(err)
	}
	state, err := inspectSetupState(w.root.Path)
	if err != nil {
		t.Fatal(err)
	}
	w.setupState = state
	c := toEast.choices
	if err := linkipc.DecodeStrict([]byte(w.routes), &c.routes); err != nil {
		t.Fatal(err)
	}
	text, err := toWest.choices.offer(toWest.local).encode()
	if err != nil {
		t.Fatal(err)
	}
	c.allow = "asker,other"
	plan, err := c.pair(w, text)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.apply(); err != nil {
		t.Fatal(err)
	}
	c.allow = "other,asker"
	same, err := c.pair(w, text)
	if err != nil || same.changes() != "none, all records match" {
		t.Fatalf("reordering recipients requires a write: %v", err)
	}
	// Another approved plan changes the recipients before this one
	// acquires the pairing and binding locks.
	c.allow = "other"
	other, err := c.pair(w, text)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.apply(); err != nil {
		t.Fatal(err)
	}
	if err := same.apply(); !errors.Is(err, errSetupChanged) {
		t.Fatalf("stale plan returned %v, want a changed-input refusal", err)
	}
	pair, err := xferv3.LoadPairing(w.root.Path, toEast.line.Host)
	if err != nil || len(pair.AllowIn) != 1 || pair.AllowIn[0].String() != "other" || pair.Digest != toEast.line.Digest() {
		t.Fatalf("lost the newer recipient or changed the identity: %v", err)
	}
}

// A review found that setup could overwrite a new route after waiting for
// the binding lock. The inner check must run before the first pin is saved.
func TestLinkSetupRechecksRouteAfterLockWait(t *testing.T) {
	toEast, _ := setupOffers(t)
	file, err := linkipc.OpenBindingsLock()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if held, err := lock.TryLock(file); err != nil || !held {
		t.Fatalf("hold binding lock: %v, %v", held, err)
	}
	synctest.Test(t, func(t *testing.T) {
		done := make(chan error, 1)
		go func() { done <- toEast.apply() }()
		synctest.Wait()
		settings := filepath.Join(filepath.Dir(file.Name()), linkipc.SettingsName)
		if err := os.WriteFile(settings, []byte(`{"version":1,"listen":["127.0.0.1:4301"]}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := lock.Unlock(file); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, errSetupChanged) {
			t.Fatalf("route changed while waiting, got %v", err)
		}
	})
	if pin, err := readPinState(toEast.pin.root, toEast.line.Host); err != nil || pin != nil {
		t.Fatalf("pin after route change: present=%t, err=%v", pin != nil, err)
	}
}

// Review found setup refusals that left a stale link with no usable repair.
func TestLinkSetupShowsHowToRemoveAStaleLink(t *testing.T) {
	for _, change := range []string{"recreated queue", "empty directory", "removed pairing"} {
		t.Run(change, func(t *testing.T) {
			p, _ := configuredLink(t)
			if change == "removed pairing" {
				if err := runPeerRemove([]string{"--root", p.Path, "--host", "east", "--confirm-host", "east"}); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Rename(p.Path, filepath.Join(t.TempDir(), "old")); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(p.Path, 0700); err != nil {
					t.Fatal(err)
				}
				if change == "recreated queue" {
					if err := fsq.EnsureAgentDirs(p.Path, "asker"); err != nil {
						t.Fatal(err)
					}
				}
			}
			_, err := inspectSetupState(p.Path)
			if err == nil || !strings.Contains(err.Error(), "amq-bridge link remove --root "+hookfile.ShellQuote(p.Path)+" --peer east") {
				t.Errorf("setup repair: %v", err)
			}
			if change == "empty directory" {
				if err == nil || !strings.Contains(err.Error(), "move the empty directory") {
					t.Fatalf("repair omitted the step before unlink: %v", err)
				}
				if err := os.Rename(p.Path, filepath.Join(t.TempDir(), "empty")); err != nil {
					t.Fatal(err)
				}
			}
			if err := runLink([]string{"remove", "--root", p.Path, "--peer", "east"}); err != nil {
				t.Fatal(err)
			}
			if _, err := inspectSetupState(p.Path); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// In review setup offered to change the sender while the last removed
// peer still had a transfer signed under the old host name.
func TestLinkSetupKeepsHostWhileMailIsOwed(t *testing.T) {
	p, peer := configuredLink(t)
	dest, _ := xferv3.ParseDest("east/claude")
	cfg := bridge.EnqueueConfig{Root: p.Path, SourceHost: "west", SourceHandle: "asker"}
	if err := putPinned(cfg, dest, testMessage(t, "question", "p2p/asker__claude", "asker", "Ready?")); err != nil {
		t.Fatal(err)
	}
	if err := runLink([]string{"remove", "--root", p.Path, "--peer", "east"}); err != nil {
		t.Fatal(err)
	}
	if err := runPeerRemove([]string{"--root", p.Path, "--host", "east", "--confirm-host", "east"}); err != nil {
		t.Fatal(err)
	}
	canRename := func() bool {
		t.Helper()
		state, err := inspectSetupState(p.Path)
		if err != nil {
			t.Fatal(err)
		}
		return (setupLocal{setupState: state, transport: testTransportID}).canNameHost()
	}
	if canRename() {
		t.Error("setup offered a new host name with an outstanding transfer")
	}
	pending, err := xferv3.ListTxMetadataForInspection(p.Path, peer)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending transfer count = %d, err = %v", len(pending), err)
	}
	// Review found that a missing host-id with the signing key still
	// present sent installed users to a source script instead of recovery.
	if err := os.Remove(bridge.HostIDPath(p.Path)); err != nil {
		t.Fatal(err)
	}
	_, err = inspectSetupState(p.Path)
	discard := "amq-bridge discard --root " + shellQuoteDialArg(p.Path) + " --peer east --id " + pending[0].ID.String()
	if err == nil || !strings.Contains(err.Error(), "Restore the original bridge/host-id") || !strings.Contains(err.Error(), discard) {
		t.Fatalf("missing host-id with waiting mail: %v", err)
	}
	writeHostID(t, p.Path, cfg.SourceHost)
	if err := xferv3.Discard(p.Path, peer, pending[0].ID); err != nil {
		t.Fatal(err)
	}
	if !canRename() {
		t.Fatal("settled mail still blocked renaming the unpaired host")
	}
}

// Review found that a different setup version caused an endless paste retry.
func TestLinkSetupExplainsDifferentOfferFormat(t *testing.T) {
	_, _, err := parseOffer("amq-link2.example")
	if err == nil || errors.Is(err, errInvalidOffer) || !strings.Contains(err.Error(), "same AMQ release") {
		t.Fatalf("different setup format: %v", err)
	}
}
