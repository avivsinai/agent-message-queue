//go:build darwin || linux

package main

import (
	"context"
	"sync"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
)

// Default membership never changes. Each opted-in issuer can lend a
// connection to its own guests only. A disposable invite key reaches the
// join handler but cannot reserve or use a circuit.
type admission struct {
	mu       sync.RWMutex
	grants   map[peer.ID]guestGrant
	pending  map[peer.ID]*rendezvous
	reserved map[peer.ID]network.Conn
	circuits map[network.Stream][2]peer.ID
	onChange func()
}

type guestGrant struct {
	stream network.Stream
	guests map[peer.ID]bool
}

type rendezvous struct {
	conn    network.Conn
	ctx     context.Context
	cancel  context.CancelFunc
	joined  chan network.Stream
	claimed bool
}

func (m *relayMembers) issuer(id peer.ID) bool {
	config := m.current.Load()
	return m.cert.Load() != nil && config.members[id] && config.issuers[id]
}

// Exactly one stream owns a snapshot. A lost acknowledgement cannot
// leave a grant alive after the publisher abandons its stream.
func (m *relayMembers) grant(stream network.Stream, ids map[peer.ID]bool) (guestGrant, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	owner := stream.Conn().RemotePeer()
	if !m.issuer(owner) || stream.Conn().IsClosed() {
		return guestGrant{}, false
	}
	if m.grants == nil {
		m.grants = make(map[peer.ID]guestGrant)
	}
	old := m.grants[owner]
	m.grants[owner] = guestGrant{stream, ids}
	return old, true
}

func (m *relayMembers) withdraw(stream network.Stream) guestGrant {
	m.mu.Lock()
	defer m.mu.Unlock()
	owner := stream.Conn().RemotePeer()
	if g := m.grants[owner]; g.stream == stream {
		delete(m.grants, owner)
		return g
	}
	return guestGrant{}
}

func (m *relayMembers) permits(owner, guest peer.ID) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.permitsLocked(owner, guest)
}

func (m *relayMembers) permitsLocked(owner, guest peer.ID) bool {
	g := m.grants[owner]
	return g.guests[guest] && m.issuer(owner) && !g.stream.Conn().IsClosed()
}

func (m *relayMembers) admitted(id peer.ID) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.admittedLocked(id)
}

func (m *relayMembers) admittedLocked(id peer.ID) bool {
	for owner := range m.grants {
		if m.permitsLocked(owner, id) {
			return true
		}
	}
	return false
}

func (m *relayMembers) waiting(id peer.ID) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p := m.pending[id]
	return p != nil && p.ctx.Err() == nil && m.issuer(p.conn.RemotePeer()) && !p.conn.IsClosed()
}

func (m *relayMembers) register(id peer.ID, p *rendezvous) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.issuer(p.conn.RemotePeer()) || p.conn.IsClosed() || m.has(id) || m.pending[id] != nil || len(m.pending) >= int(m.current.Load().limits.Circuits) {
		return false
	}
	if m.pending == nil {
		m.pending = make(map[peer.ID]*rendezvous)
	}
	m.pending[id] = p
	return true
}

func (m *relayMembers) take(id peer.ID) *rendezvous {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.pending[id]
	if p == nil || p.claimed || p.ctx.Err() != nil || !m.issuer(p.conn.RemotePeer()) || p.conn.IsClosed() {
		return nil
	}
	p.claimed = true
	return p
}

func (m *relayMembers) forget(conn network.Conn) {
	m.mu.Lock()
	if m.reserved[conn.RemotePeer()] == conn {
		delete(m.reserved, conn.RemotePeer())
	}
	for _, p := range m.pending {
		if p.conn == conn {
			p.cancel()
		}
	}
	cb := m.onChange
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (m *relayMembers) setOnChange(fn func()) {
	m.mu.Lock()
	m.onChange = fn
	m.mu.Unlock()
}

func (m *relayMembers) counts() (reservations, circuits int64) {
	m.mu.RLock()
	reservations = int64(len(m.reserved))
	circuits = int64(len(m.circuits))
	m.mu.RUnlock()
	return reservations, circuits
}

func (m *relayMembers) revoke() []guestGrant {
	m.mu.Lock()
	defer m.mu.Unlock()
	var revoked []guestGrant
	for owner, g := range m.grants {
		if !m.issuer(owner) {
			delete(m.grants, owner)
			revoked = append(revoked, g)
		}
	}
	for _, p := range m.pending {
		if !m.issuer(p.conn.RemotePeer()) {
			p.cancel()
		}
	}
	return revoked
}
