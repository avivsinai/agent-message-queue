//go:build darwin || linux

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	rcmgr "github.com/libp2p/go-libp2p/p2p/host/resource-manager"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/relay"
	"github.com/libp2p/go-libp2p/p2p/transport/websocket"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

// relayMembers is the relay's list of transport keys. It can reserve and
// connect for them, and for nobody else.
type relayMembers struct {
	current atomic.Pointer[relayConfig]
}

func (m *relayMembers) has(id peer.ID) bool { return m.current.Load().members[id] }

func (m *relayMembers) AllowReserve(id peer.ID, _ ma.Multiaddr) bool { return m.has(id) }
func (m *relayMembers) AllowConnect(from peer.ID, _ ma.Multiaddr, to peer.ID) bool {
	return m.has(from) && m.has(to)
}

// runRelay serves until ctx ends. It reads the files beside its configuration
// and nothing else: no AMQ home, no queue and no member key.
func runRelay(ctx context.Context, path string, say *reporter) error {
	config, err := loadRelay(path)
	if err != nil {
		return err
	}
	server, err := startRelay(config, say)
	if err != nil {
		return err
	}
	defer func() { server.close() }()
	tick := time.NewTicker(reloadEvery)
	defer tick.Stop()
	said := ""
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		next, err := loadRelay(path)
		if err == nil {
			err = server.reload(next)
		} else if !errors.Is(err, errMalformed) {
			// Without a list that can be trusted, nobody is a member.
			closed := *server.members.current.Load()
			closed.members = nil
			server.use(&closed)
		}
		if err == nil && server.outdated(next) {
			server.close()
			replacement, failed := startRelay(next, say)
			if failed != nil {
				err = fmt.Errorf("the changed listen address or limits do not work: %w", failed)
				// The members of the edit still apply.
				last := *server.config
				last.members = next.members
				if replacement, failed = startRelay(&last, say); failed != nil {
					return failed
				}
				replacement.refused = next
			}
			server = replacement
		}
		text := ""
		if err != nil {
			text = err.Error()
		}
		if text != "" && text != said {
			say.linef("warning: %s", text)
		}
		said = text
	}
}

// relayServer is one running relay with fixed listen address and limits.
type relayServer struct {
	config  *relayConfig
	refused *relayConfig // an edit of the fixed parts that did not start
	node    *node
	gate    *gate
	relay   *relay.Relay
	members *relayMembers
	cert    atomic.Pointer[tls.Certificate]
}

// outdated reports an edit of the listen address or the limits, which need a
// new server. An edit that failed is not tried again until it changes.
func (s *relayServer) outdated(next *relayConfig) bool {
	same := func(a *relayConfig) bool {
		return a != nil && a.limits == next.limits && a.listen.Equal(next.listen)
	}
	return !same(s.config) && !same(s.refused)
}

func startRelay(config *relayConfig, say *reporter) (_ *relayServer, err error) {
	s := &relayServer{config: config, members: &relayMembers{}}
	s.members.current.Store(config)
	key, id, err := loadIdentity(filepath.Join(config.dir, config.identity))
	if err != nil {
		return nil, err
	}
	if err := s.loadCertificate(config); err != nil {
		return nil, err
	}
	s.gate = &gate{
		dial:   func(peer.ID, ma.Multiaddr) bool { return false },
		accept: func(ma.Multiaddr) bool { return true },
		keep: func(way network.Direction, id peer.ID, remote ma.Multiaddr) bool {
			return way == network.DirInbound && viaRelay(remote) == "" && s.members.has(id)
		},
	}
	l := config.limits
	s.node, err = newNode(key, s.gate, l.resources(), int(2*l.ReservationsPerIP))
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = s.node.Close()
		}
	}()
	ws, err := websocket.New(s.node.upgrader, s.node.limits, nil,
		websocket.WithHandshakeTimeout(openLimit),
		websocket.WithTLSConfig(&tls.Config{
			MinVersion:     tls.VersionTLS12,
			GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return s.cert.Load(), nil },
		}))
	if err != nil {
		return nil, err
	}
	if err := s.node.swarm.AddTransport(ws); err != nil {
		return nil, err
	}
	resources := relay.DefaultResources()
	resources.Limit = &relay.RelayLimit{Duration: time.Duration(l.CircuitSeconds) * time.Second, Data: l.CircuitBytes}
	resources.ReservationTTL = time.Duration(l.ReservationSeconds) * time.Second
	resources.MaxReservations = int(l.Reservations)
	resources.MaxReservationsPerIP = int(l.ReservationsPerIP)
	resources.MaxReservationsPerASN = int(l.Reservations)
	resources.MaxCircuits = int(l.CircuitsPerMember)
	resources.BufferSize = copyBuffer
	s.relay, err = relay.New(s.node.host, relay.WithResources(resources), relay.WithACL(s.members),
		// A member knows the relay's address from its own settings.
		relay.WithReservationAddressFilter(func(ma.Multiaddr) bool { return false }))
	if err != nil {
		return nil, err
	}
	if err := s.node.swarm.Listen(config.listen); err != nil {
		return nil, fmt.Errorf("cannot listen: %w", err)
	}
	say.linef("relay %s ready on %s for %d members", id, config.listen, len(config.members))
	return s, nil
}

// resources gives the library's resource manager finite totals. A circuit has
// two streams at the relay. The 16 streams on top carry requests.
func (l relayLimits) resources() rcmgr.PartialLimitConfig {
	conns, members := int(2*l.Reservations+64), int(l.CircuitsPerMember)
	streams := int(2*l.Circuits + 16)
	return rcmgr.PartialLimitConfig{
		System:              bounds(conns, streams+conns, l.MemoryBytes),
		Transient:           bounds(64, 128, l.MemoryBytes/8),
		Service:             map[string]rcmgr.ResourceLimits{relay.ServiceName: bounds(conns, streams, l.MemoryBytes)},
		ServicePeerDefault:  bounds(8, 2*members+16, l.MemoryBytes/4),
		ProtocolDefault:     bounds(conns, streams, l.MemoryBytes),
		ProtocolPeerDefault: bounds(8, 2*members+16, l.MemoryBytes/4),
		PeerDefault:         bounds(8, 2*members+16, l.MemoryBytes/4),
	}
}

func (s *relayServer) loadCertificate(config *relayConfig) error {
	chain, err := linkipc.ReadOwned(config.dir, config.cert, maxSettings, 0)
	if err != nil {
		return fmt.Errorf("relay certificate: %w", err)
	}
	key, err := linkipc.ReadOwned(config.dir, config.key, maxSettings, 0o600)
	if err != nil {
		return fmt.Errorf("relay certificate key: %w", err)
	}
	cert, err := tls.X509KeyPair(chain, key)
	if err != nil {
		return errors.New("relay certificate and key are missing or do not belong together")
	}
	s.cert.Store(&cert)
	return nil
}

// reload puts the members and the certificate of next in force. A certificate
// that cannot be used leaves the present one in place.
func (s *relayServer) reload(next *relayConfig) error {
	s.use(next)
	if next.identity != s.config.identity {
		return errors.New("a changed identity file name needs a restart")
	}
	return s.loadCertificate(next)
}

// use replaces the members and closes every connection of a removed one, which
// ends its reservation and its circuits.
func (s *relayServer) use(config *relayConfig) {
	s.members.current.Store(config)
	s.node.sweep(s.gate)
}

func (s *relayServer) close() {
	_ = s.relay.Close()
	_ = s.node.Close()
}
