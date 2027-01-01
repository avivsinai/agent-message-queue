//go:build darwin || linux

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	rcmgr "github.com/libp2p/go-libp2p/p2p/host/resource-manager"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/relay"
	"github.com/libp2p/go-libp2p/p2p/transport/websocket"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

// relayMembers is the relay's list of transport keys. It can reserve and
// connect for them, and for nobody else. Without a certificate it serves
// nobody.
type relayMembers struct {
	admission
	current atomic.Pointer[relayConfig]
	cert    atomic.Pointer[tls.Certificate]
}

func (m *relayMembers) has(id peer.ID) bool {
	return m.cert.Load() != nil && m.current.Load().members[id]
}

func (m *relayMembers) AllowReserve(id peer.ID, _ ma.Multiaddr) bool {
	return m.has(id) || m.admitted(id)
}
func (m *relayMembers) AllowConnect(from peer.ID, _ ma.Multiaddr, to peer.ID) bool {
	return m.has(from) && m.has(to) || m.permits(from, to) || m.permits(to, from)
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
		} else if errors.Is(err, errMalformed) {
			if lost := server.reload(server.members.current.Load()); lost != nil {
				err = fmt.Errorf("%w; %w", err, lost)
			}
		} else {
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
				last.members, last.issuers = next.members, next.issuers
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
		server.writeStatus()
	}
}

// relayServer is one running relay with fixed listen address and limits.
type relayServer struct {
	config    *relayConfig
	refused   *relayConfig // an edit of the fixed parts that did not start
	node      *node
	gate      *gate
	relay     *relay.Relay
	members   *relayMembers
	status    *statusWriter
	configGen atomic.Int64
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
			return way == network.DirInbound && viaRelay(remote) == "" && (s.members.has(id) || s.members.admitted(id) || s.members.waiting(id))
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
			MinVersion:       tls.VersionTLS13,
			CurvePreferences: []tls.CurveID{tls.X25519MLKEM768, tls.X25519},
			GetCertificate:   func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return s.members.cert.Load(), nil },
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
	resources.MaxReservationsPerIP = config.reservationsPerAddress()
	resources.MaxReservationsPerASN = int(l.Reservations)
	resources.MaxCircuits = int(l.CircuitsPerMember)
	resources.BufferSize = copyBuffer
	s.relay, err = relay.New(stopHost{s.node.host, openLimit, s.members}, relay.WithResources(resources), relay.WithACL(s.members),
		// A member knows the relay's address from its own settings.
		relay.WithReservationAddressFilter(func(ma.Multiaddr) bool { return false }))
	if err != nil {
		return nil, err
	}
	s.node.host.SetStreamHandler(guestsProtocol, s.setGuests)
	s.node.host.SetStreamHandler(inviteProtocol, s.invite)
	s.node.host.SetStreamHandler(joinProtocol, s.join)
	s.node.swarm.Notify(&network.NotifyBundle{
		ConnectedF:    func(network.Network, network.Conn) { s.writeStatus() },
		DisconnectedF: func(_ network.Network, c network.Conn) { s.members.forget(c); s.writeStatus() },
	})
	if err := s.node.swarm.Listen(config.listen); err != nil {
		return nil, fmt.Errorf("cannot listen: %w", err)
	}
	s.configGen.Store(1)
	if w, werr := newStatusWriter(config.dir, relayStatusName); werr == nil {
		s.status = w
		s.members.onChange = s.writeStatus
		s.node.sec.setOnChange(s.writeStatus)
		s.writeStatus()
	}
	say.linef("relay %s ready on %s for %d members", id, config.listen, len(config.members))
	return s, nil
}

// reservationsPerAddress bounds the reservations of one client address. Behind a
// proxy on the same computer every client has the loopback address, so on a
// loopback listener one address may use the total. The library already exempts
// loopback clients from the connection limit of one address.
func (c *relayConfig) reservationsPerAddress() int {
	if manet.IsIPLoopback(c.listen) {
		return int(c.limits.Reservations)
	}
	return int(c.limits.ReservationsPerIP)
}

// resources gives the library's resource manager finite totals. A circuit has
// one inbound and one outbound stream at the relay. The 16 inbound streams on
// top carry requests.
func (l relayLimits) resources() rcmgr.PartialLimitConfig {
	conns, members := int(2*l.Reservations+64), int(l.CircuitsPerMember)
	streams := int(2*l.Circuits + 16)
	service := bounds(conns, streams, l.MemoryBytes)
	service.StreamsInbound, service.StreamsOutbound = rcmgr.LimitVal(l.Circuits+16), rcmgr.LimitVal(l.Circuits)
	// Connections that are not authenticated yet have their own bound. On a
	// public listener one address cannot use up its places.
	early := int(4*l.ReservationsPerIP + 64)
	return rcmgr.PartialLimitConfig{
		System:              bounds(conns, streams+conns, l.MemoryBytes),
		Transient:           bounds(early, 2*early, l.MemoryBytes/8),
		Service:             map[string]rcmgr.ResourceLimits{relay.ServiceName: service},
		ServicePeerDefault:  bounds(8, 2*members+16, l.MemoryBytes/4),
		ProtocolDefault:     bounds(conns, streams, l.MemoryBytes),
		ProtocolPeerDefault: bounds(8, 2*members+16, l.MemoryBytes/4),
		PeerDefault:         bounds(8, 2*members+16, l.MemoryBytes/4),
	}
}

// loadCertificate puts the certificate of config in force. A malformed one
// leaves the present state. A missing or untrusted file withdraws it.
func (s *relayServer) loadCertificate(config *relayConfig) error {
	read := func(what, name string, mode os.FileMode) ([]byte, error) {
		data, err := linkipc.ReadOwned(config.dir, name, maxSettings, mode)
		if err == nil && data == nil {
			err = fmt.Errorf("%s is missing", name)
		}
		if err != nil {
			s.members.cert.Store(nil)
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		return data, nil
	}
	chain, err := read("relay certificate", config.cert, 0)
	if err != nil {
		return err
	}
	key, err := read("relay certificate key", config.key, 0o600)
	if err != nil {
		return err
	}
	cert, err := tls.X509KeyPair(chain, key)
	if err != nil {
		return fmt.Errorf("relay certificate: %w: it is not a PEM certificate with its key", errMalformed)
	}
	s.members.cert.Store(&cert)
	return nil
}

// reload puts the members and the certificate of next in force.
func (s *relayServer) reload(next *relayConfig) error {
	err := s.loadCertificate(next)
	s.use(next)
	if err == nil {
		s.configGen.Add(1)
	}
	if err == nil && next.identity != s.config.identity {
		err = errors.New("a changed identity file name needs a restart")
	}
	s.writeStatus()
	return err
}

// use replaces the members and closes every connection that is no longer
// allowed, which ends its reservation and its circuits.
func (s *relayServer) use(config *relayConfig) {
	s.members.current.Store(config)
	for _, g := range s.members.revoke() {
		s.endGrant(g, nil)
	}
	s.node.sweep(s.gate)
}

func (s *relayServer) writeStatus() {
	if s.status == nil {
		return
	}
	reservations, circuits := s.members.counts()
	limits := s.config.limits
	conns := s.node.sec.snapshot(func(peer.ID, string) string { return "member-to-relay" })
	s.status.write(statusSnapshot{
		Mode:             "relay",
		PeerID:           s.node.id.String(),
		ConfigGeneration: s.configGen.Load(),
		ObservedAt:       time.Now().UTC(),
		Ready:            s.members.cert.Load() != nil,
		Connections:      conns,
		Resources: statusResources{
			Circuits:     newResource(int64Ptr(circuits), int64Ptr(limits.Circuits), "circuits"),
			Reservations: newResource(int64Ptr(reservations), int64Ptr(limits.Reservations), "reservations"),
			CircuitBytes: newResource(nil, int64Ptr(limits.CircuitBytes), "bytes"),
		},
	})
}

func (s *relayServer) close() {
	if s.status != nil {
		s.status.close()
	}
	_ = s.relay.Close()
	_ = s.node.Close()
}
