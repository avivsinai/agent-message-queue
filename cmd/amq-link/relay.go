//go:build darwin || linux

package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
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
			server.configOK.Store(err == nil)
		} else if errors.Is(err, errMalformed) {
			if lost := server.reloadWith(server.members.current.Load(), true); lost != nil {
				err = fmt.Errorf("%w; %w", err, lost)
			}
		} else {
			// Without a list that can be trusted, nobody is a member.
			closed := *server.members.current.Load()
			closed.members = nil
			server.configOK.Store(false)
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
	config     *relayConfig
	refused    *relayConfig // an edit of the fixed parts that did not start
	node       *node
	gate       *gate
	relay      *relay.Relay
	members    *relayMembers
	status     atomic.Pointer[statusWriter]
	configGen  atomic.Int64
	configOK   atomic.Bool
	certDigest atomic.Pointer[[32]byte]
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
	if config.name == "" {
		config.name = "relay.json"
	}
	s := &relayServer{config: config, members: &relayMembers{}}
	s.members.current.Store(config)
	s.configGen.Store(1)
	s.configOK.Store(true)
	key, id, err := loadIdentity(filepath.Join(config.dir, config.identity))
	if err != nil {
		return nil, err
	}
	if _, err := s.loadCertificate(config); err != nil {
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
			if w := s.status.Load(); w != nil {
				w.close()
			}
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
		DisconnectedF: func(_ network.Network, c network.Conn) { s.members.forget(c) },
	})
	if err := s.node.swarm.Listen(config.listen); err != nil {
		return nil, fmt.Errorf("cannot listen: %w", err)
	}
	// Reserve the status generation only after Listen succeeds so a failed
	// duplicate start never clobbers a live relay's generation or state file.
	protected := []string{config.name, config.identity, config.cert, config.key}
	if w, werr := newStatusWriter(config.dir, relayStatusFileName(config.name), protected, func(err error) {
		say.linef("warning: status: %v", err)
	}); werr != nil {
		say.linef("warning: status disabled: %v", werr)
	} else {
		s.status.Store(w)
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
func (s *relayServer) loadCertificate(config *relayConfig) (bool, error) {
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
		return false, err
	}
	key, err := read("relay certificate key", config.key, 0o600)
	if err != nil {
		return false, err
	}
	cert, err := tls.X509KeyPair(chain, key)
	if err != nil {
		return false, fmt.Errorf("relay certificate: %w: it is not a PEM certificate with its key", errMalformed)
	}
	h := sha256.New()
	_, _ = h.Write(chain)
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(key)
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	prev := s.certDigest.Swap(&sum)
	changed := prev != nil && *prev != sum
	s.members.cert.Store(&cert)
	return changed, nil
}

func relayConfigEqual(a, b *relayConfig) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.name == b.name &&
		a.identity == b.identity &&
		a.cert == b.cert &&
		a.key == b.key &&
		a.limits == b.limits &&
		a.listen.Equal(b.listen) &&
		maps.Equal(a.members, b.members) &&
		maps.Equal(a.issuers, b.issuers)
}

// reload puts the members and the certificate of next in force.
func (s *relayServer) reload(next *relayConfig) error {
	return s.reloadWith(next, false)
}

func (s *relayServer) reloadWith(next *relayConfig, retained bool) error {
	prev := s.members.current.Load()
	certChanged, err := s.loadCertificate(next)
	cfgChanged := !retained && !relayConfigEqual(prev, next)
	s.use(next)
	if err == nil && (cfgChanged || (!retained && certChanged)) {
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
	w := s.status.Load()
	if w == nil {
		return
	}
	reservations, circuits := s.members.counts()
	limits := s.config.limits
	conns, total, fullPQC, truncated := s.node.sec.snapshot(func(peer.ID, string) string { return "member-to-relay" })
	cur := s.members.current.Load()
	var extra []string
	if cur != nil {
		extra = []string{cur.name, cur.identity, cur.cert, cur.key}
	}
	w.write(statusSnapshot{
		Mode:                 "relay",
		ConfigName:           s.config.name,
		PeerID:               s.node.id.String(),
		ConfigGeneration:     s.configGen.Load(),
		ObservedAt:           time.Now().UTC(),
		Ready:                boolPtr(s.configOK.Load() && s.members.cert.Load() != nil),
		PQC:                  fullPQC,
		ConnectionsTotal:     intPtr(total),
		ConnectionsTruncated: truncated,
		Connections:          conns,
		Resources: &statusResources{
			Circuits:     newResource(int64Ptr(circuits), int64Ptr(limits.Circuits), "circuits"),
			Reservations: newResource(int64Ptr(reservations), int64Ptr(limits.Reservations), "reservations"),
			CircuitBytes: newResource(nil, int64Ptr(limits.CircuitBytes), "bytes"),
		},
	}, extra...)
}

func (s *relayServer) close() {
	if w := s.status.Load(); w != nil {
		w.close()
	}
	_ = s.relay.Close()
	_ = s.node.Close()
}
