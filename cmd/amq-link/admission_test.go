//go:build darwin || linux

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/multiformats/go-multistream"
)

func TestRelayGuestNeedsNamedIssuerAndLiveReservation(t *testing.T) {
	key, owner := transportIdentity(t)
	otherKey, other := transportIdentity(t)
	_, guest := transportIdentity(t)
	_, second := transportIdentity(t)
	bindPeers(t, owner, other)
	relay, route := testRelay(t, defaultRelayLimits(), owner, other)
	a := atRelay(t, key, route)
	b := atRelay(t, otherKey, route)
	conn := a.node.swarm.ConnsToPeer(route.id)[0]
	ctx, cancel := context.WithTimeout(t.Context(), openLimit)
	defer cancel()
	ids := []string{guest.String(), second.String()}
	m := relay.members
	if _, err := publishGuests(ctx, conn, ids); err == nil || m.AllowReserve(guest, nil) {
		t.Fatal("default relay granted guests")
	}
	config := *relay.config
	config.issuers = map[peer.ID]bool{owner: true}
	relay.use(&config)
	if _, err := publishGuests(ctx, b.node.swarm.ConnsToPeer(route.id)[0], ids); err == nil {
		t.Fatal("unlisted issuer granted guests")
	}
	grant, err := publishGuests(ctx, conn, ids)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = grant.Reset() }()
	if !m.AllowReserve(guest, nil) || !m.AllowConnect(owner, nil, guest) || !m.AllowConnect(guest, nil, owner) || !m.AllowConnect(owner, nil, other) {
		t.Fatal("lost authorized circuit")
	}
	for _, pair := range [][2]peer.ID{{guest, other}, {other, guest}, {guest, second}, {second, guest}} {
		if m.AllowConnect(pair[0], nil, pair[1]) {
			t.Fatal("cross-issuer or guest-to-guest circuit")
		}
	}
	changed, err := publishGuests(ctx, conn, ids[1:])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = changed.Reset() }()
	if m.AllowReserve(guest, nil) || !m.AllowReserve(second, nil) {
		t.Fatal("snapshot did not replace guest list")
	}
	relay.use(relay.config)
	if m.AllowReserve(second, nil) || m.AllowConnect(owner, nil, second) {
		t.Fatal("issuer revocation retained admission")
	}
	relay.use(&config)
	if m.AllowReserve(second, nil) {
		t.Fatal("stale grant returned after config reload")
	}
}

// Discard the acknowledgement after the server has accepted the IDs.
// The abandoned stream must withdraw the grant on the same connection.
func TestResetGuestPublicationWithdrawsAdmission(t *testing.T) {
	key, owner := transportIdentity(t)
	_, guest := transportIdentity(t)
	bindPeers(t, guest)
	relay, route := testRelay(t, defaultRelayLimits(), owner)
	config := *relay.config
	config.issuers = map[peer.ID]bool{owner: true}
	relay.use(&config)
	c := atRelay(t, key, route)
	conn := c.node.swarm.ConnsToPeer(route.id)[0]
	ctx, cancel := context.WithTimeout(t.Context(), openLimit)
	defer cancel()
	s, err := conn.NewStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := multistream.SelectProtoOrFail(guestsProtocol, s); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(append([]byte{0, 1}, guest.String()...)); err != nil {
		t.Fatal(err)
	}
	awaitCondition(t, "published guest", func() bool { return relay.members.admitted(guest) })
	if err := s.Reset(); err != nil {
		t.Fatal(err)
	}
	awaitCondition(t, "abandoned grant", func() bool { return !relay.members.admitted(guest) })
	if conn.IsClosed() {
		t.Fatal("reset disconnected the issuer")
	}
}

// An ordinary reservation can outlive the issuer's grant. Revoke the
// latter before the next renewal and check both kinds of caller.
func TestReadyAfterGuestLeaseLoss(t *testing.T) {
	key, owner := transportIdentity(t)
	_, guest := transportIdentity(t)
	_, ordinary := transportIdentity(t)
	bindPeers(t, guest)
	relay, route := testRelay(t, defaultRelayLimits(), owner, ordinary)
	config := *relay.config
	config.issuers = map[peer.ID]bool{owner: true}
	relay.use(&config)
	c := atRelay(t, key, route)
	next := *route
	next.guests = []string{guest.String()}
	if err := c.link.use(&next); err != nil {
		t.Fatal(err)
	}
	if _, err := c.link.reserve(t.Context(), &next); err != nil {
		t.Fatal(err)
	}
	c.link.end(&next, nil)
	defer c.link.lease.close()
	ctx, cancel := context.WithTimeout(t.Context(), openLimit)
	defer cancel()
	if _, err := c.link.ready(ctx, guest); err != nil {
		t.Fatal(err)
	}
	relay.use(relay.config)
	select {
	case <-c.link.lease.lost:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := c.link.ready(ctx, guest); !errors.Is(err, errGuests) {
		t.Fatalf("guest ready after revocation: %v", err)
	}
	if _, err := c.link.ready(ctx, ordinary); err != nil {
		t.Fatalf("ordinary reservation interrupted: %v", err)
	}
}

func TestInviteIssuersAreDistinctMembers(t *testing.T) {
	_, owner := transportIdentity(t)
	_, other := transportIdentity(t)
	path := filepath.Join(socketHome(t), "relay.json")
	for _, test := range []struct {
		issuers string
		ok      bool
	}{
		{fmt.Sprintf("%q", owner), true},
		{fmt.Sprintf("%q", other), false},
		{fmt.Sprintf("%q,%q", owner, owner), false},
		{`"*"`, false},
	} {
		data := fmt.Sprintf(`{"version":1,"identity":"relay.pem","key":"key.pem","certificate":"cert.pem","listen":"127.0.0.1:443","members":[%q],"pairing_issuers":[%s]}`, owner, test.issuers)
		writeFile(t, path, []byte(data))
		parsed, err := loadRelay(path)
		if (err == nil) != test.ok || err == nil && !parsed.issuers[owner] {
			t.Fatalf("issuer set %q: %v", test.issuers, err)
		}
	}
}

func TestPairingTLSVerifiesPinAndNegotiatesHybrid(t *testing.T) {
	issuerKey, issuer := transportIdentity(t)
	clientKey, client := transportIdentity(t)
	_, wrong := transportIdentity(t)
	for _, pin := range []peer.ID{issuer, wrong} {
		left, right := net.Pipe()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		type outcome struct {
			conn *tls.Conn
			id   peer.ID
			err  error
		}
		accepted := make(chan outcome, 1)
		go func() {
			conn, id, err := securePair(ctx, left, issuerKey, "")
			accepted <- outcome{conn, id, err}
		}()
		conn, id, err := securePair(ctx, right, clientKey, pin)
		got := <-accepted
		cancel()
		_ = left.Close()
		_ = right.Close()
		if pin == wrong {
			if err == nil {
				t.Fatal("accepted the wrong issuer pin")
			}
			continue
		}
		if err != nil || got.err != nil || id != issuer || got.id != client {
			t.Fatalf("peer identity: %v / %v", err, got.err)
		}
		for _, c := range []*tls.Conn{conn, got.conn} {
			state := c.ConnectionState()
			if !state.HandshakeComplete || state.Version != tls.VersionTLS13 || state.CurveID != tls.X25519MLKEM768 {
				t.Fatalf("pairing negotiated %x, %v", state.Version, state.CurveID)
			}
		}
	}
}
