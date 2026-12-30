//go:build darwin || linux

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/peerstore"
	"github.com/libp2p/go-libp2p/core/transport"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/client"
	libp2pws "github.com/libp2p/go-libp2p/p2p/transport/websocket"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
)

const (
	retryFirst = time.Second
	// An idle receiver cannot be called until it reserves again. Leave
	// room in the 30-second recovery window for the sender's next try.
	retryMost = 8 * time.Second
	// watchEvery is how often the link looks for a wake or a changed route.
	watchEvery = 5 * time.Second
)

var errRoute = errors.New("no route to the peer is configured")

// relayDialer is the member's only WebSocket dialer. It serves the one relay
// of the settings in force.
type relayDialer struct {
	current atomic.Pointer[libp2pws.WebsocketTransport]
}

var (
	_ transport.Transport    = (*relayDialer)(nil)
	_ transport.SkipResolver = (*relayDialer)(nil)
)

func (d *relayDialer) CanDial(addr ma.Multiaddr) bool {
	_, err := addr.ValueForProtocol(ma.P_WS)
	return err == nil && viaRelay(addr) == "" && d.current.Load() != nil
}
func (d *relayDialer) Protocols() []int { return []int{ma.P_WS} }
func (d *relayDialer) Proxy() bool      { return false }

// use points the dialer at another relay, with its TLS name and its roots.
func (d *relayDialer) use(n *node, route *relayRoute) error {
	ws, err := libp2pws.New(n.upgrader, n.limits, nil,
		libp2pws.WithHandshakeTimeout(openLimit),
		libp2pws.WithTLSClientConfig(&tls.Config{
			MinVersion:       tls.VersionTLS13,
			CurvePreferences: []tls.CurveID{tls.X25519MLKEM768, tls.X25519},
			ServerName:       route.name,
			RootCAs:          route.roots,
		}))
	if err != nil {
		return err
	}
	d.current.Store(ws)
	return nil
}

// SkipResolve leaves the relay's name to the dialer, because a proxy may be the
// only one that can resolve it.
func (d *relayDialer) SkipResolve(context.Context, ma.Multiaddr) bool { return true }

func (d *relayDialer) Dial(ctx context.Context, addr ma.Multiaddr, id peer.ID) (_ transport.CapableConn, err error) {
	defer func() {
		// The library indexes the phrase of a proxy's answer without looking
		// whether there is one.
		if recover() != nil {
			err = errors.New("")
		}
		if err != nil && throughProxy(addr) {
			err = proxyError{err}
		}
	}()
	return d.current.Load().Dial(ctx, addr, id)
}

// throughProxy asks what the library asks before it dials addr.
func throughProxy(addr ma.Multiaddr) bool {
	_, host, err := manet.DialArgs(addr)
	if err != nil || websocket.DefaultDialer.Proxy == nil {
		return false
	}
	proxy, err := websocket.DefaultDialer.Proxy(&http.Request{URL: &url.URL{Scheme: "https", Host: host}})
	return err == nil && proxy != nil
}

// proxyError is a failure on the way to the relay through the configured proxy.
type proxyError struct{ error }

func (e proxyError) Unwrap() error { return e.error }

// reason tells what the proxy did. The library returns only the phrase of a
// proxy's answer. The phrase shown is the standard one, never the text that
// arrived.
func (e proxyError) reason() string {
	if e.Error() == "" {
		return "the proxy sent an answer without a reason"
	}
	for code := 300; code < 600; code++ {
		if e.Error() == http.StatusText(code) {
			return "the proxy answered " + e.Error()
		}
	}
	return "connection lost at the configured proxy or behind it"
}

func (d *relayDialer) Listen(ma.Multiaddr) (transport.Listener, error) {
	return nil, errors.New("a member does not listen for WebSockets")
}

// relayLink keeps one connection and one reservation at the relay. It is the
// only code that connects to the relay.
type relayLink struct {
	node   *node
	dialer *relayDialer
	say    *reporter
	poke   chan struct{} // the settings, the route or the need changed

	// Only run publishes guest changes, on the connection that reserved.
	lease   *guestLease
	mu      sync.Mutex
	granted *guestLease // last acknowledged lease for this reservation, guarded by mu
	route   *relayRoute
	up      bool
	last    error         // why the latest attempt failed
	settled chan struct{} // closed while no attempt is in progress
}

func newRelayLink(n *node, dialer *relayDialer, say *reporter) *relayLink {
	l := &relayLink{node: n, dialer: dialer, say: say, poke: make(chan struct{}, 1), settled: make(chan struct{})}
	n.swarm.Notify(&network.NotifyBundle{DisconnectedF: func(_ network.Network, c network.Conn) {
		l.mu.Lock()
		lost := l.route != nil && l.route.id == c.RemotePeer() && n.swarm.Connectedness(l.route.id) != network.Connected
		l.mu.Unlock()
		if lost {
			l.wake()
		}
	}})
	return l
}

func (l *relayLink) wake() {
	select {
	case l.poke <- struct{}{}:
	default:
	}
}

// use changes the relay. The old connection is closed by the caller's sweep.
func (l *relayLink) use(route *relayRoute) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if (route == nil) == (l.route == nil) && (route == nil || route.raw == l.route.raw) {
		if route != nil && !slices.Equal(l.route.guests, route.guests) {
			l.route = route
			l.begin()
			l.wake()
		}
		return nil
	}
	if route != nil {
		if err := l.dialer.use(l.node, route); err != nil {
			return err
		}
	}
	if old := l.route; old != nil {
		_ = l.node.swarm.ClosePeer(old.id)
		l.node.host.Peerstore().ClearAddrs(old.id)
	}
	l.route, l.last = route, nil
	l.begin()
	l.wake()
	return nil
}

// begin marks a new attempt. The caller holds mu.
func (l *relayLink) begin() {
	l.up = false
	select {
	case <-l.settled:
		l.settled = make(chan struct{})
	default:
	}
}

// run keeps the link until ctx ends.
func (l *relayLink) run(ctx context.Context) {
	defer func() { l.lease.close() }()
	retry := retryFirst
	said := ""
	watch := newWatcher()
	for ctx.Err() == nil {
		l.mu.Lock()
		route := l.route
		connected := route != nil && l.node.swarm.Connectedness(route.id) == network.Connected
		if !l.up || !connected {
			l.begin()
		}
		l.mu.Unlock()
		if route == nil {
			l.lease.close()
			l.lease = nil
			said = ""
			l.sleep(ctx, watch, time.Hour)
			continue
		}
		started := time.Now()
		expires, err := l.reserve(ctx, route)
		if ctx.Err() != nil || !l.end(route, err) {
			continue
		}
		state := "relay " + short(route.id) + " ready"
		if errors.Is(err, errGuests) {
			state += "; guest admission unavailable, check pairing_issuers"
		} else if err != nil {
			state = "relay " + short(route.id) + " unavailable: " + reason(err)
		}
		if state != said {
			l.say.linef("%s (%s)", state, elapsed(started))
			said = state
		}
		if err == nil {
			retry = retryFirst
			l.sleep(ctx, watch, max(time.Until(expires)/2, time.Second))
			continue
		}
		// A guest publication can be refused on an otherwise healthy
		// reservation. Keep ordinary circuits up while retrying the grant.
		if !errors.Is(err, errGuests) {
			l.lease.close()
			l.lease = nil
			_ = l.node.swarm.ClosePeer(route.id)
			if connected {
				continue
			}
		}
		if l.sleep(ctx, watch, retry) {
			// What failed on the old network may work now.
			retry = retryFirst
		} else {
			retry = min(2*retry, retryMost)
		}
	}
}

// end records the result of an attempt, unless the relay has changed since.
func (l *relayLink) end(route *relayRoute, err error) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.route != route {
		return false
	}
	l.up, l.last = err == nil || errors.Is(err, errGuests), err
	l.granted = nil
	if err == nil {
		l.granted = l.lease
	}
	select {
	case <-l.settled:
	default:
		close(l.settled)
	}
	return true
}

// sleep waits for d, a poke or a changed network, which it reports.
func (l *relayLink) sleep(ctx context.Context, watch *watcher, d time.Duration) (changed bool) {
	var lost <-chan struct{}
	if l.lease != nil {
		lost = l.lease.lost
	}
	end := time.NewTimer(d)
	defer end.Stop()
	tick := time.NewTicker(watchEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-end.C:
			return false
		case <-l.poke:
			return false
		case <-lost:
			return true
		case <-tick.C:
			if watch.changed() {
				return true
			}
		}
	}
}

// reserve connects if needed and renews the reservation, which also proves
// that a present connection still works.
func (l *relayLink) reserve(ctx context.Context, route *relayRoute) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, openLimit)
	defer cancel()
	// This loop paces its own attempts. The swarm's record of failures would
	// only outlive a wake or a route change.
	l.node.swarm.Backoff().Clear(route.id)
	book := l.node.host.Peerstore()
	book.ClearAddrs(route.id)
	book.AddAddr(route.id, route.addr, peerstore.PermanentAddrTTL)
	conn, err := l.node.swarm.DialPeer(ctx, route.id)
	if err != nil {
		return time.Time{}, err
	}
	reservation, err := client.Reserve(ctx, boundHost{l.node.host, ctx}, peer.AddrInfo{ID: route.id})
	if err != nil {
		if ended := context.Cause(ctx); ended != nil {
			err = ended
		}
		return time.Time{}, err
	}
	if err := l.updateGuests(ctx, conn, route); err != nil {
		return time.Time{}, errGuests
	}
	return reservation.Expiration, nil
}

// ready waits for the relay within ctx. During a pause between attempts it
// asks for a new one, so the answer is never older than the caller.
func (l *relayLink) ready(ctx context.Context, id peer.ID) (*relayRoute, error) {
	l.mu.Lock()
	route := l.route
	if route == nil {
		l.mu.Unlock()
		return nil, errRoute
	}
	if l.up && l.node.swarm.Connectedness(route.id) == network.Connected {
		defer l.mu.Unlock()
		return l.routeFor(id)
	}
	select {
	case <-l.settled:
		l.begin()
		l.wake()
	default:
	}
	settled := l.settled
	l.mu.Unlock()
	var ended error
	select {
	case <-settled:
	case <-ctx.Done():
		ended = ctx.Err()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case ended == nil && l.up && l.route == route:
		return l.routeFor(id)
	case l.last != nil:
		return nil, l.last
	case ended != nil:
		return nil, ended
	default:
		return nil, errRoute
	}
}

// A failed guest update leaves unrelated member-to-member dials ready.
// The caller holds mu and has checked the reservation.
func (l *relayLink) routeFor(id peer.ID) (*relayRoute, error) {
	if len(l.route.guests) != 0 && !l.granted.live() && slices.Contains(l.route.guests, id.String()) {
		return nil, errGuests
	}
	return l.route, nil
}

// watcher notices a wake and a changed set of local addresses.
type watcher struct {
	seen  time.Time
	addrs string
}

func newWatcher() *watcher { return &watcher{seen: time.Now(), addrs: localAddrs()} }

func (w *watcher) changed() bool {
	now := time.Now()
	// The monotonic clock stands still while the machine sleeps.
	slept := now.Round(0).Sub(w.seen.Round(0))-now.Sub(w.seen) > watchEvery || now.Sub(w.seen) > 4*watchEvery
	addrs := localAddrs()
	moved := addrs != w.addrs
	w.seen, w.addrs = now, addrs
	return slept || moved
}

func localAddrs() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	return fmt.Sprint(addrs)
}

func elapsed(since time.Time) time.Duration { return time.Since(since).Round(time.Millisecond) }
