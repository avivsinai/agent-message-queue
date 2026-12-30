//go:build darwin || linux

package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/multiformats/go-multistream"
)

const (
	guestsProtocol = "/amq/link/guests/1.0.0"
	maxGuests      = 256
	transportSize  = 52
)

var errGuests = errors.New("relay did not accept guest admission")

// One stream represents the lifetime of a snapshot. An idle issuer sends
// no refresh traffic; a relay revocation wakes the reservation loop.
type guestLease struct {
	stream network.Stream
	route  *relayRoute
	lost   chan struct{}
}

func (g *guestLease) live() bool {
	if g == nil {
		return false
	}
	select {
	case <-g.lost:
		return false
	default:
		return true
	}
}

func (g *guestLease) close() {
	if g != nil {
		_ = g.stream.Reset()
		<-g.lost
	}
}

func (l *relayLink) updateGuests(ctx context.Context, conn network.Conn, route *relayRoute) error {
	if old := l.lease; old != nil {
		if old.stream.Conn() == conn && old.route == route && old.live() {
			return nil
		}
		l.lease = nil
		defer old.close()
	}
	if len(route.guests) == 0 {
		return nil
	}
	s, err := publishGuests(ctx, conn, route.guests)
	if err != nil {
		return err
	}
	lease := &guestLease{stream: s, route: route, lost: make(chan struct{})}
	l.lease = lease
	go func() { var b [1]byte; _, _ = s.Read(b[:]); close(lease.lost) }()
	return nil
}

func publishGuests(ctx context.Context, c network.Conn, guests []string) (network.Stream, error) {
	if len(guests) == 0 || len(guests) > maxGuests {
		return nil, errGuests
	}
	s, err := c.NewStream(ctx)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = s.Reset() })
	err = multistream.SelectProtoOrFail(guestsProtocol, s)
	if err == nil {
		data := binary.BigEndian.AppendUint16(nil, uint16(len(guests)))
		for _, id := range guests {
			data = append(data, id...)
		}
		_, err = s.Write(data)
	}
	if err == nil {
		err = readReady(s)
	}
	if !stop() || err != nil {
		_ = s.Reset()
		return nil, errGuests
	}
	return s, nil
}

func readReady(r io.Reader) error {
	var ack [1]byte
	if _, err := io.ReadFull(r, ack[:]); err != nil || ack[0] != 1 {
		return errors.New("relay did not accept the request")
	}
	return nil
}

// setGuests replaces the complete list on a live issuer connection. Relay
// restarts need no database. Reservations and binding changes republish it.
func (s *relayServer) setGuests(stream network.Stream) {
	defer func() { _ = stream.Close() }()
	_ = stream.SetDeadline(time.Now().Add(openLimit))
	issuer := stream.Conn().RemotePeer()
	if !s.members.issuer(issuer) {
		return
	}
	var count uint16
	if binary.Read(stream, binary.BigEndian, &count) != nil || count == 0 || count > maxGuests {
		return
	}
	ids := map[peer.ID]bool{}
	for range count {
		id, err := readTransport(stream)
		if err != nil || id == issuer || id == s.node.id || ids[id] {
			return
		}
		ids[id] = true
	}
	old, ok := s.members.grant(stream, ids)
	if !ok {
		return
	}
	s.endGrant(old, ids)
	defer func() { s.endGrant(s.members.withdraw(stream), nil) }()
	if _, err := stream.Write([]byte{1}); err != nil {
		return
	}
	_ = stream.SetDeadline(time.Time{})
	var extra [1]byte
	_, _ = stream.Read(extra[:])
}

// Removing one issuer must also end its existing circuits if the guest
// remains eligible through another issuer. Static members retain their
// independent access.
func (s *relayServer) endGrant(g guestGrant, keep map[peer.ID]bool) {
	if g.stream == nil {
		return
	}
	_ = g.stream.Reset()
	owner := g.stream.Conn().RemotePeer()
	m := s.members
	var closeConns []network.Conn
	var reset []network.Stream
	// Snapshot the affected connections and streams before releasing the
	// admission lock. A new grant can then open its own circuits safely.
	m.mu.RLock()
	shared := make(map[peer.ID]bool)
	for id := range g.guests {
		if keep[id] || m.has(id) || m.permitsLocked(owner, id) {
			continue
		}
		if m.admittedLocked(id) {
			shared[id] = true
		} else {
			closeConns = append(closeConns, s.node.swarm.ConnsToPeer(id)...)
		}
	}
	for stream, pair := range m.circuits {
		if pair[0] == owner && shared[pair[1]] || pair[1] == owner && shared[pair[0]] {
			reset = append(reset, stream)
		}
	}
	m.mu.RUnlock()
	for _, stream := range reset {
		_ = stream.Reset()
	}
	for _, conn := range closeConns {
		_ = conn.Close()
	}
}

func readTransport(r io.Reader) (peer.ID, error) {
	var id [transportSize]byte
	if _, err := io.ReadFull(r, id[:]); err != nil {
		return "", err
	}
	return parsePeer(string(id[:]))
}
