//go:build darwin || linux

package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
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
		go func() { done <- p.applyBefore(deadline) }()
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
