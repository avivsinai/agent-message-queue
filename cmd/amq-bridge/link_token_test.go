//go:build darwin || linux

package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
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
			if err := p.apply(); err != nil {
				t.Fatal(err)
			}
			if state, err := p.existing(); err != nil || !state.paired || !state.bound {
				t.Fatalf("before rollback: %+v, %v", state, err)
			}
			if err := p.unconfirmed(context.Canceled); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "rolled back") {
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

// Review of #3185: losing the server after the laptop publishes is
// ambiguous. Keep the local record but never present it as confirmed.
func TestJoinReportsUnconfirmedSave(t *testing.T) {
	p, _ := setupOffers(t)
	if err := p.apply(); err != nil {
		t.Fatal(err)
	}
	pipe := pairPipe{applied: &p}
	err := pipe.finish(context.Canceled)
	if err == nil || !strings.Contains(err.Error(), "server did not confirm") || !strings.Contains(err.Error(), "amq-bridge link remove") {
		t.Fatalf("missing local recovery instructions: %v", err)
	}
	if state, err := p.existing(); err != nil || !state.bound || !state.paired {
		t.Fatalf("local records: %+v, %v", state, err)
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
