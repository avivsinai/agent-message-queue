//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/libp2p/go-libp2p/core/connmgr"
	"github.com/libp2p/go-libp2p/core/control"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/core/sec"
	"github.com/libp2p/go-libp2p/core/transport"
	blank "github.com/libp2p/go-libp2p/p2p/host/blank"
	"github.com/libp2p/go-libp2p/p2p/host/eventbus"
	"github.com/libp2p/go-libp2p/p2p/host/peerstore/pstoremem"
	rcmgr "github.com/libp2p/go-libp2p/p2p/host/resource-manager"
	"github.com/libp2p/go-libp2p/p2p/muxer/yamux"
	"github.com/libp2p/go-libp2p/p2p/net/swarm"
	"github.com/libp2p/go-libp2p/p2p/net/upgrader"
	"github.com/libp2p/go-libp2p/p2p/security/noise"
	libp2ptls "github.com/libp2p/go-libp2p/p2p/security/tls"
	ma "github.com/multiformats/go-multiaddr"
	"github.com/multiformats/go-multistream"
)

const (
	// openLimit bounds every opening: a connection, a protocol selection or a
	// local adapter. The wire contract gives the same five seconds.
	openLimit = 5 * time.Second
	// streamWindow is the most unread data one stream may hold in memory. It
	// carries 40 MB/s at 100 ms.
	streamWindow = 4 << 20
)

// node is one libp2p endpoint with nothing that finds or tells addresses: the
// blank host has no identify, no hole punching, no port mapping and no
// discovery, so a peer learns only the connection it already has.
type node struct {
	id       peer.ID
	swarm    *swarm.Swarm
	host     host.Host
	upgrader transport.Upgrader
	limits   network.ResourceManager
	sec      *secTracker
}

// newNode closes everything it opened if it fails.
func newNode(key crypto.PrivKey, gate connmgr.ConnectionGater, limits rcmgr.PartialLimitConfig, perIP int) (_ *node, err error) {
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		return nil, err
	}
	store, err := pstoremem.NewPeerstore()
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = store.Close()
		}
	}()
	if err := store.AddPrivKey(id, key); err != nil {
		return nil, err
	}
	if err := store.AddPubKey(id, key.GetPublic()); err != nil {
		return nil, err
	}
	// The scale is fixed, so the bounds do not depend on the machine.
	manager, err := rcmgr.NewResourceManager(
		rcmgr.NewFixedLimiter(limits.Build(rcmgr.DefaultLimits.Scale(256<<20, 1024))),
		rcmgr.WithMetricsDisabled(),
		rcmgr.WithLimitPerSubnet(
			[]rcmgr.ConnLimitPerSubnet{{PrefixLength: 32, ConnCount: perIP}},
			[]rcmgr.ConnLimitPerSubnet{{PrefixLength: 56, ConnCount: perIP}},
		),
	)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = manager.Close()
		}
	}()
	bus := eventbus.NewBus()
	sw, err := swarm.NewSwarm(id, store, bus,
		swarm.WithConnectionGater(gate),
		swarm.WithResourceManager(manager),
		swarm.WithDialTimeout(openLimit),
		swarm.WithDialTimeoutLocal(openLimit),
		swarm.WithUDPBlackHoleSuccessCounter(nil),
		swarm.WithIPv6BlackHoleSuccessCounter(nil),
	)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = sw.Close()
		}
	}()
	mux := *yamux.DefaultTransport
	mux.MaxStreamWindowSize = streamWindow
	muxers := []upgrader.StreamMuxer{{ID: yamux.ID, Muxer: &mux}}
	// Prefer libp2p TLS 1.3 (Go's crypto/tls negotiates hybrid X25519MLKEM768
	// post-quantum key exchange by default) ahead of classical Noise so paired
	// peers get end-to-end PQ confidentiality while keeping rolling-upgrade
	// compatibility with Noise-only peers.
	tlsSec, err := libp2ptls.New(libp2ptls.ID, key, muxers)
	if err != nil {
		return nil, err
	}
	noiseSec, err := noise.New(noise.ID, key, muxers)
	if err != nil {
		return nil, err
	}
	tracker := newSecTracker()
	up, err := upgrader.New([]sec.SecureTransport{tracker.wrap(tlsSec), tracker.wrap(noiseSec)}, muxers, nil, manager, gate, upgrader.WithAcceptTimeout(openLimit))
	if err != nil {
		return nil, err
	}
	h := blank.NewBlankHost(sw, blank.WithEventBus(bus))
	if h == nil {
		return nil, fmt.Errorf("cannot start the transport host")
	}
	// The host's own handler waits for a protocol name without a limit.
	sw.SetStreamHandler(func(s network.Stream) {
		_ = s.SetDeadline(s.Stat().Opened.Add(openLimit))
		name, handle, err := h.Mux().Negotiate(s)
		if err != nil {
			_ = s.Reset()
			return
		}
		_ = s.SetDeadline(time.Time{})
		_ = handle(name, s)
	})
	return &node{id: id, swarm: sw, host: h, upgrader: up, limits: manager, sec: tracker}, nil
}

// The blank host closes its swarm. The peer store and the resource
// manager each run a separate worker owned by the code that opened them.
func (n *node) Close() error {
	return errors.Join(n.host.Close(), n.host.Peerstore().Close(), n.limits.Close())
}

// boundHost gives one relay request a stream that ends with ctx. The circuit
// client bounds its own requests by a minute only, and it selects the protocol
// without any bound.
type boundHost struct {
	host.Host
	ctx context.Context
}

func (h boundHost) NewStream(_ context.Context, id peer.ID, names ...protocol.ID) (network.Stream, error) {
	// Only the relay link connects to the relay. A request never does.
	s, err := h.Network().NewStream(network.WithNoDial(h.ctx, "use the present relay connection"), id)
	if err != nil {
		return nil, err
	}
	context.AfterFunc(h.ctx, func() { _ = s.Reset() })
	name, err := multistream.SelectOneOf(names, s)
	if err != nil {
		_ = s.Reset()
		return nil, err
	}
	return s, s.SetProtocol(name)
}

// stopHost bounds the relay's requests to the far member of a circuit. The
// relay counts a circuit for both members before the far one answers, while the
// library selects the protocol without a limit and waits a minute for the
// answer.
type stopHost struct {
	host.Host
	within  time.Duration
	members *relayMembers
}

func (h stopHost) NewStream(ctx context.Context, id peer.ID, names ...protocol.ID) (network.Stream, error) {
	ctx, cancel := context.WithTimeout(ctx, h.within)
	defer cancel()
	// A pairing helper shares the issuer's identity but never reserves.
	// Its invitation stream must not attract circuits to that connection.
	conn := h.members.reservation(id)
	if conn == nil {
		return nil, errors.New("no reserving connection")
	}
	s, err := conn.NewStream(ctx)
	if err != nil {
		return nil, err
	}
	opening := time.AfterFunc(h.within, func() { _ = s.Reset() })
	name, err := multistream.SelectOneOf(names, s)
	if err == nil {
		err = s.SetProtocol(name)
	}
	if err != nil {
		_ = s.Reset()
		return nil, err
	}
	return stopStream{s, opening}, nil
}

// stopStream ends unless the far member answers in time.
type stopStream struct {
	network.Stream
	opening *time.Timer
}

// SetDeadline without a time is how the relay marks the answer.
func (s stopStream) SetDeadline(t time.Time) error {
	if t.IsZero() {
		s.opening.Stop()
	}
	return s.Stream.SetDeadline(t)
}

// viaRelay returns the relay that carries a circuit, or "" for a direct
// connection.
func viaRelay(addr ma.Multiaddr) peer.ID {
	if _, err := addr.ValueForProtocol(ma.P_CIRCUIT); err != nil {
		return ""
	}
	before, _ := ma.SplitFunc(addr, func(c ma.Component) bool { return c.Protocol().Code == ma.P_CIRCUIT })
	text, err := before.ValueForProtocol(ma.P_P2P)
	if err != nil {
		return "unknown"
	}
	id, err := peer.Decode(text)
	if err != nil {
		return "unknown"
	}
	return id
}

// gate turns two questions into the library's connection gater: may this
// address be used, and may this authenticated key keep this connection.
type gate struct {
	dial   func(peer.ID, ma.Multiaddr) bool
	accept func(remote ma.Multiaddr) bool
	keep   func(network.Direction, peer.ID, ma.Multiaddr) bool
}

var _ connmgr.ConnectionGater = (*gate)(nil)

func (g *gate) InterceptPeerDial(p peer.ID) bool                 { return g.dial(p, nil) }
func (g *gate) InterceptAddrDial(p peer.ID, a ma.Multiaddr) bool { return g.dial(p, a) }
func (g *gate) InterceptAccept(c network.ConnMultiaddrs) bool    { return g.accept(c.RemoteMultiaddr()) }
func (g *gate) InterceptSecured(d network.Direction, p peer.ID, c network.ConnMultiaddrs) bool {
	return g.keep(d, p, c.RemoteMultiaddr())
}
func (g *gate) InterceptUpgraded(c network.Conn) (bool, control.DisconnectReason) {
	return g.keep(c.Stat().Direction, c.RemotePeer(), c.RemoteMultiaddr()), 0
}

// sweep closes every connection that the gate would refuse now.
func (n *node) sweep(g *gate) {
	for _, c := range n.swarm.Conns() {
		if ok, _ := g.InterceptUpgraded(c); !ok {
			_ = c.Close()
		}
	}
}
