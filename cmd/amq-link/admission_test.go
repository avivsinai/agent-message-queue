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
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/proto"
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

// Review found that the issuer's invitation stream displaced its running
// companion as the destination of ordinary circuits.
func TestInvitationKeepsIssuerReachable(t *testing.T) {
	key, owner := transportIdentity(t)
	callerKey, caller := transportIdentity(t)
	_, temporary := transportIdentity(t)
	bindPeers(t, owner, caller)
	server, route := testRelay(t, defaultRelayLimits(), owner, caller)
	config := *server.config
	config.issuers = map[peer.ID]bool{owner: true}
	server.use(&config)
	atRelay(t, key, route)
	near := atRelay(t, callerKey, route)

	// Like the foreground helper, this node shares the key but has no
	// reservation or STOP handler.
	helper, err := newNode(key, nil, memberLimits(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = helper.Close() })
	var dialer relayDialer
	if err := dialer.use(helper, route); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	conn, err := dialer.Dial(ctx, route.addr, route.id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	invite, err := conn.OpenStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = invite.Close() }()
	if err := multistream.SelectProtoOrFail(inviteProtocol, invite); err != nil {
		t.Fatal(err)
	}
	if _, err := invite.Write([]byte(temporary.String())); err != nil {
		t.Fatal(err)
	}
	if err := readReady(invite); err != nil {
		t.Fatal(err)
	}
	check := func(stage string) {
		t.Helper()
		circuit, _, err := near.connect(ctx, owner)
		if err != nil {
			t.Fatalf("issuer unreachable %s: %v", stage, err)
		}
		_ = circuit.Close()
	}
	check("while inviting")
	pending := server.members.take(temporary)
	if pending == nil {
		t.Fatal("invitation disappeared")
	}
	check("after the invitation was claimed")
	pending.cancel()
	awaitCondition(t, "invitation removed", func() bool {
		server.members.mu.RLock()
		defer server.members.mu.RUnlock()
		return server.members.pending[temporary] == nil
	})
	check("while the helper connection is still closing")
}

// Review found that withdrawing one issuer's grant also cut a guest's
// circuit to a second issuer that still admitted it.
func TestWithdrawalKeepsOtherIssuerCircuit(t *testing.T) {
	aKey, a := transportIdentity(t)
	bKey, b := transportIdentity(t)
	guestKey, guest := transportIdentity(t)
	bindPeers(t, a, b, guest)
	server, route := testRelay(t, defaultRelayLimits(), a, b)
	config := *server.config
	config.issuers = map[peer.ID]bool{a: true, b: true}
	server.use(&config)
	first, second := atRelay(t, aKey, route), atRelay(t, bKey, route)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for _, issuer := range []*companion{first, second} {
		grant, err := publishGuests(ctx, issuer.node.swarm.ConnsToPeer(route.id)[0], []string{guest.String()})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = grant.Reset() }()
	}
	client := atRelay(t, guestKey, route)
	live, _, err := client.connect(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = live.Close() }()
	revoked, _, err := second.connect(ctx, guest)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = revoked.Close() }()
	conn := server.node.swarm.ConnsToPeer(guest)[0]
	if len(conn.GetStreams()) != 2 {
		t.Fatal("expected both guest circuits")
	}
	withdrawal := config
	withdrawal.issuers = map[peer.ID]bool{a: true}
	server.use(&withdrawal)
	if conn.IsClosed() {
		t.Fatal("withdrawing B disconnected a guest still admitted by A")
	}
	awaitCondition(t, "withdrawn circuit only", func() bool {
		streams := conn.GetStreams()
		return len(streams) == 1 && streams[0].Protocol() == proto.ProtoIDv2Hop
	})
	if !server.members.AllowConnect(guest, nil, a) || server.members.AllowConnect(b, nil, guest) {
		t.Fatal("withdrawal affected the wrong grant")
	}
}
