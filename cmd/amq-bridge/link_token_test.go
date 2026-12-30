//go:build darwin || linux

package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

func TestInviteBindsEntireOfferAndBothSeatLists(t *testing.T) {
	west, east := setupOffers(t)
	o := east.choices.offer(east.local)
	o.Direct = nil
	o.Relay = &linkipc.PublicRelay{URL: "wss://relay.example.org", TLSName: "relay.example.org", TransportID: west.local.transport}
	now := time.Unix(1_800_000_000, 0)
	token, open, err := newInvitation(o, "hosted", "asker,reader", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(open.GuestPublic) != 32 || len(open.GuestSeed) != 0 {
		t.Fatal("issuer retained a secret")
	}
	original, err := parseInvitation(token, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseInvitation(token, now.Add(linkipc.PairLifetime)); !errors.Is(err, errInvite) {
		t.Fatal("accepted expired invitation")
	}
	digest := sha256.Sum256([]byte(token))
	offer, err := west.choices.offer(west.local).encode()
	if err != nil {
		t.Fatal(err)
	}
	accept := func(token string) bool {
		b, err := json.Marshal(joinRequest{Token: token, Offer: offer})
		if err != nil {
			t.Fatal(err)
		}
		got, err := checkJoin(b, digest)
		return err == nil && got == offer
	}
	if !accept(token) || accept(rand.Text()) {
		t.Fatal("wrong credential decision")
	}
	for _, change := range []func(*invitation){
		func(i *invitation) { i.Server.Project = "other" },
		func(i *invitation) { i.Server.Session = "other" },
		func(i *invitation) { i.Server.Bridge = west.local.line },
		func(i *invitation) {
			i.Server.Relay = &linkipc.PublicRelay{URL: "wss://other.example.org", TLSName: "other.example.org", TransportID: west.local.transport}
		},
		func(i *invitation) { i.Expires++ },
		func(i *invitation) { i.Allow += ",other" },
		func(i *invitation) { i.Laptop = "other" },
		func(i *invitation) { i.Seed = []byte(rand.Text())[:32] },
	} {
		edit := original
		change(&edit)
		altered, err := edit.encode()
		if err != nil || accept(altered) {
			t.Fatal("accepted modified invitation")
		}
	}
	for _, bad := range []string{"", "*", "asker,*", "asker,asker", "east/asker", "asker,"} {
		if checkSeats(bad) == nil {
			t.Errorf("invalid seat set %q", bad)
		}
	}
}

// Review of #3185: a lost receipt must retract both services and only
// the trust created by this invitation. Run without a relay or helper.
func TestUnconfirmedInvitationPreservesEarlierPin(t *testing.T) {
	for _, name := range []string{"new", "pinned"} {
		t.Run(name, func(t *testing.T) {
			p, _ := setupOffers(t)
			if name == "pinned" {
				pinPeer(t, &p)
			}
			if err := p.apply(); err != nil {
				t.Fatal(err)
			}
			if state, err := p.existing(); err != nil || !state.paired || !state.bound {
				t.Fatalf("before rollback: %+v, %v", state, err)
			}
			if err := p.unconfirmed(context.Canceled); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "No link to east remains here") {
				t.Fatalf("unconfirmed: %v", err)
			}
			if state, err := p.existing(); err != nil || state != p.before {
				t.Fatalf("after rollback: %+v, %v", state, err)
			}
			table, err := linkipc.ReadBindings()
			if err != nil {
				t.Fatal(err)
			}
			for _, service := range []linkipc.Service{linkipc.Mail, linkipc.Who} {
				if _, ok := table.Find(service, p.binding.Root, p.binding.Host); ok {
					t.Errorf("kept %s binding", service)
				}
			}
		})
	}
}

// Review of #3185: cancellation before a save is not an invalid token.
// A saved link remains unconfirmed, and an expired invitation keeps its text.
func TestPairPipeFinishReportsOutcome(t *testing.T) {
	p, _ := setupOffers(t)
	if err := p.apply(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		pipe  pairPipe
		err   error
		wants []string
	}{
		{name: "cancelled before save", err: context.Canceled, wants: []string{"invitation cancelled; nothing was linked"}},
		{name: "expired before save", err: errInvite, wants: []string{errInvite.Error()}},
		{name: "cancelled after save", pipe: pairPipe{applied: &p}, err: context.Canceled, wants: []string{"server did not confirm", "amq-bridge link remove"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.pipe.finish(errors.Is(tc.err, context.Canceled), tc.err)
			if err == nil {
				t.Fatal("missing outcome error")
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("got %v, want text %q", err, want)
				}
			}
		})
	}
	if state, err := p.existing(); err != nil || !state.bound || !state.paired {
		t.Fatalf("local records: %+v, %v", state, err)
	}
}

// pinPeer gives the peer an earlier pin without a link.
func pinPeer(t *testing.T, p *setupPeer) {
	t.Helper()
	if err := xferv3.AcknowledgeEmptyLedger(p.pin.root); err != nil {
		t.Fatal(err)
	}
	if err := p.pin.store(); err != nil {
		t.Fatal(err)
	}
	var err error
	p.local.setupState, err = inspectSetupState(p.pin.root)
	if err != nil {
		t.Fatal(err)
	}
	p.before, err = p.existing()
	if err != nil || !p.before.paired || p.before.bound {
		t.Fatalf("existing pin: %+v, %v", p.before, err)
	}
}

// Review finding on #3197: a cancellation hid the outcome of a save that had
// already begun when a write failed.
func TestCancelledSaveSaysOutcome(t *testing.T) {
	for _, tc := range []struct {
		name          string
		pinned, peers bool
		sync          int
	}{
		{name: "peer", peers: true, sync: 1},
		{name: "half pin", peers: true, sync: 2},
		{name: "link", sync: 1},
		{name: "pinned", pinned: true, sync: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := setupOffers(t)
			p.binding.Invitation.Relay = p.local.transport
			if tc.pinned {
				pinPeer(t, &p)
			}
			dir, err := linkipc.Dir()
			if err != nil {
				t.Fatal(err)
			}
			if tc.peers {
				dir = filepath.Join(p.pin.root, "bridge", "peers")
			}
			syncs := 0
			t.Cleanup(fsq.SetPackageSyncDirFaultForTest(func(at string) error {
				if at == dir {
					syncs++
				}
				if at != dir || syncs != tc.sync {
					return nil
				}
				return errors.New("sync failed")
			}))
			var pipe pairPipe
			saved := pipe.confirm(t.Context(), p, time.Now().Add(time.Minute).Unix())
			if err := pipe.finish(true, saved); err == nil || !strings.Contains(err.Error(), "No link to east remains here") {
				t.Fatalf("cancelled during the save: %v (save: %v)", err, saved)
			}
			if state, err := p.existing(); err != nil || state != p.before {
				t.Fatalf("records after the save: %+v, %v", state, err)
			}
		})
	}
}

// Review finding on #3197: a failed pin must neither delete nor complete an
// older half pairing.
func TestFailedPinKeepsOldPeer(t *testing.T) {
	p, _ := setupOffers(t)
	pinPeer(t, &p)
	root, host := p.pin.root, p.pin.peer.Host()
	if err := bridge.DeleteTrusted(root, host.String()); err != nil {
		t.Fatal(err)
	}
	peers := filepath.Join(root, "bridge", "peers")
	t.Cleanup(fsq.SetPackageSyncDirFaultForTest(func(at string) error {
		if at == peers {
			return errors.New("sync failed")
		}
		return nil
	}))
	if err := p.pin.store(); err == nil {
		t.Fatal("the pin reported success")
	}
	if _, err := xferv3.LoadPeer(root, host); err != nil {
		t.Errorf("the old peer record: %v", err)
	}
	if _, err := os.Stat(bridge.TrustedPath(root, host.String())); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the signing key stayed: %v", err)
	}
}

// An invite can expire while waiting for a writer that started before it.
func TestInviteExpiresBeforeAcquiringBindingLock(t *testing.T) {
	p, _ := setupOffers(t)
	f, err := linkipc.OpenBindingsLock()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if ok, err := lock.TryLock(f); err != nil || !ok {
		t.Fatal("could not hold the binding lock")
	}
	synctest.Test(t, func(t *testing.T) {
		deadline := time.Now().Add(200 * time.Millisecond)
		done := make(chan error, 1)
		go func() { done <- p.applyBefore(t.Context(), deadline) }()
		synctest.Wait()
		time.Sleep(time.Until(deadline))
		if err := lock.Unlock(f); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expired plan: %v", err)
		}
	})
	if pin, err := readPinState(p.pin.root, p.line.Host); err != nil || pin != nil {
		t.Fatalf("trust changed after expiry: %v", err)
	}
}
