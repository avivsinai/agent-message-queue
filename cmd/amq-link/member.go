//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/transport"
	rcmgr "github.com/libp2p/go-libp2p/p2p/host/resource-manager"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/client"
	"github.com/libp2p/go-libp2p/p2p/transport/tcp"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

const (
	maxExchanges   = 32 // all open exchanges of one companion
	maxPerPeer     = 8  // open exchanges with one peer
	maxOpening     = 16 // local callers that have not finished opening
	reloadEvery    = time.Second
	shutdownWithin = 5 * time.Second
)

var errStopping = errors.New("the companion is stopping")

// rules is what this member may do now: its settings and its bound peers.
type rules struct {
	member
	peers     map[peer.ID]bool
	relayOnly map[peer.ID]bool
}

// allows reports whether an exchange with id may use a direct connection, or
// the circuit through via.
func (r *rules) allows(id, via peer.ID) bool {
	if !r.peers[id] {
		return false
	}
	if via == "" {
		return r.allowDirect && !r.relayOnly[id]
	}
	return r.relay != nil && r.relay.id == via
}

// companion joins the local adapters of one user to the paired peers.
type companion struct {
	say           *reporter
	registry      *linkipc.Registry
	node          *node
	gate          *gate
	tcp           *tcp.TcpTransport
	link          *relayLink
	rules         atomic.Pointer[rules]
	status        atomic.Pointer[statusWriter]
	configGen     atomic.Int64
	configOK      atomic.Bool
	lastConfigKey string

	mu        sync.Mutex
	exchanges map[*exchange]struct{}
	stopping  bool
	working   sync.WaitGroup

	listening map[string]ma.Multiaddr
	said      map[string]string
}

// exchange is one open exchange. The companion's mu guards via and routed.
type exchange struct {
	peer   peer.ID
	via    peer.ID
	routed bool
	cancel context.CancelCauseFunc
}

func runMember(ctx context.Context, say *reporter) error {
	dir, err := linkipc.Dir()
	if err != nil {
		return err
	}
	key, _, err := loadIdentity(filepath.Join(dir, identityName))
	if err != nil {
		return err
	}
	settings, err := loadMember()
	if err != nil {
		return err
	}
	listener, err := linkipc.ListenCompanion()
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	c, err := newCompanion(key, settings, say)
	if err != nil {
		return err
	}
	defer func() { _ = c.node.Close() }()
	c.attachStatus(dir)
	defer func() {
		if w := c.status.Load(); w != nil {
			w.close()
		}
	}()
	say.linef("ready as %s with %d bound peers", c.node.id, len(c.rules.Load().peers))

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var background sync.WaitGroup
	background.Go(func() { c.link.run(ctx) })
	background.Go(func() { c.reload(ctx) })
	context.AfterFunc(ctx, func() { _ = listener.Close() })
	err = c.serve(ctx, listener)
	cancel()
	c.stop()
	background.Wait()
	return err
}

// newCompanion starts the network side. The caller closes its node.
func newCompanion(key crypto.PrivKey, settings *member, say *reporter) (_ *companion, err error) {
	c := &companion{say: say, exchanges: map[*exchange]struct{}{}, listening: map[string]ma.Multiaddr{}, said: map[string]string{}}
	c.rules.Store(&rules{})
	c.gate = &gate{
		dial: func(id peer.ID, addr ma.Multiaddr) bool {
			relay := c.rules.Load().relay
			return relay != nil && id == relay.id && (addr == nil || addr.Equal(relay.addr))
		},
		accept: func(remote ma.Multiaddr) bool {
			r := c.rules.Load()
			if via := viaRelay(remote); via != "" {
				return r.relay != nil && r.relay.id == via
			}
			return r.allowDirect
		},
		keep: func(way network.Direction, id peer.ID, remote ma.Multiaddr) bool {
			r := c.rules.Load()
			via := viaRelay(remote)
			if via == "" && way == network.DirOutbound && r.relay != nil && id == r.relay.id {
				return true
			}
			return r.allows(id, via)
		},
	}
	c.node, err = newNode(key, c.gate, memberLimits(), 4*maxPerPeer)
	if err != nil {
		return nil, err
	}
	c.registry, err = linkipc.OpenRegistry(c.node.id.String(), func(err error) { c.say.linef("warning: %v", err) })
	if err != nil {
		_ = c.node.Close()
		return nil, err
	}
	if err := c.connectors(); err != nil {
		_ = c.node.Close()
		return nil, err
	}
	c.apply(settings)
	c.configOK.Store(true)
	c.lastConfigKey = memberConfigKey(settings, c.registry.Table().TransportIDs())
	if err := c.listen(); err != nil {
		_ = c.node.Close()
		return nil, err
	}
	return c, nil
}

func (c *companion) connectors() (err error) {
	c.tcp, err = tcp.NewTCPTransport(c.node.upgrader, c.node.limits, nil, tcp.DisableReuseport(), tcp.WithConnectionTimeout(openLimit))
	if err != nil {
		return err
	}
	dialer := &relayDialer{}
	for _, t := range []transport.Transport{c.tcp, dialer} {
		if err := c.node.swarm.AddTransport(t); err != nil {
			return err
		}
	}
	if err := client.AddTransport(c.node.host, c.node.upgrader); err != nil {
		return err
	}
	c.link = newRelayLink(c.node, dialer, c.say)
	for _, service := range linkipc.Services() {
		c.node.host.SetStreamHandler(protocolOf(service), func(s network.Stream) { c.inbound(service, s) })
	}
	return nil
}

func memberLimits() rcmgr.PartialLimitConfig {
	return rcmgr.PartialLimitConfig{
		System: bounds(4*maxExchanges, 16*maxExchanges, 256<<20),
		// One address cannot use up the places for connections that are not
		// authenticated yet.
		Transient:   bounds(2*maxExchanges, 4*maxExchanges, 64<<20),
		PeerDefault: bounds(4*maxPerPeer, 8*maxPerPeer, 64<<20),
	}
}

// bounds limits a scope to conns connections, streams streams and memory bytes,
// whatever their direction.
func bounds(conns, streams int, memory int64) rcmgr.ResourceLimits {
	c, s := rcmgr.LimitVal(conns), rcmgr.LimitVal(streams)
	return rcmgr.ResourceLimits{
		Conns: c, ConnsInbound: c, ConnsOutbound: c, FD: c,
		Streams: s, StreamsInbound: s, StreamsOutbound: s, Memory: rcmgr.LimitVal64(memory),
	}
}

// apply puts settings and the bindings of this moment in force, and ends what
// they no longer allow. It does so on every reading, changed or not, so no
// difference can be missed.
func (c *companion) apply(settings *member) {
	next := &rules{member: *settings, peers: map[peer.ID]bool{}, relayOnly: map[peer.ID]bool{}}
	table := c.registry.Table()
	var guests []string
	var skipped []string
	for _, text := range table.TransportIDs() {
		id, err := peer.Decode(text)
		if err != nil || next.relay != nil && id == next.relay.id {
			// The relay carries circuits only. It never reaches a service.
			c.once("transport_id", fmt.Errorf("transport ID %.16s is invalid or belongs to the relay", text))
			continue
		}
		if policy := table.Invitation(text); policy.Relay != "" {
			if next.relay == nil || policy.Relay != next.relay.id.String() {
				skipped = append(skipped, short(id))
				continue
			}
			next.relayOnly[id] = true
			if policy.Issuer {
				guests = append(guests, text)
			}
		}
		next.peers[id] = true
	}
	var mismatch error
	if len(skipped) != 0 {
		mismatch = fmt.Errorf("skipped invited peers %v because their paired relay is not configured", skipped)
	}
	c.once("invitation relay", mismatch)
	var lost []*exchange
	c.mu.Lock()
	c.rules.Store(next)
	for x := range c.exchanges {
		if x.routed && !next.allows(x.peer, x.via) {
			lost = append(lost, x)
		}
	}
	c.mu.Unlock()
	for _, x := range lost {
		x.cancel(linkipc.ErrRevoked)
	}
	route := next.relay
	if len(guests) > 0 {
		copyRoute := *route
		copyRoute.guests = guests
		route = &copyRoute
	}
	c.once("relay", c.link.use(route))
	c.node.sweep(c.gate)
}

// once warns about a new problem under key, or forgets a solved one.
func (c *companion) once(key string, err error) {
	text := ""
	if err != nil {
		text = err.Error()
	}
	if text != "" && text != c.said[key] {
		c.say.linef("warning: %s", text)
	}
	c.said[key] = text
}

// listen opens and closes TCP listeners until they match the settings.
func (c *companion) listen() error {
	want := map[string]ma.Multiaddr{}
	for _, addr := range c.rules.Load().listen {
		want[addr.String()] = addr
	}
	for text, addr := range c.listening {
		if want[text] == nil {
			c.node.swarm.ListenClose(addr)
			delete(c.listening, text)
		}
	}
	var failed error
	for text, addr := range want {
		if c.listening[text] != nil {
			continue
		}
		if err := c.node.swarm.Listen(addr); err != nil {
			failed = fmt.Errorf("cannot listen on %s: %w", text, err)
			continue
		}
		c.listening[text] = addr
	}
	return failed
}

// reload follows the settings and the bindings until ctx ends.
func (c *companion) reload(ctx context.Context) {
	tick := time.NewTicker(reloadEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		c.refresh()
	}
}

// refresh puts the files of this moment in force. A malformed file changes
// nothing. A missing or untrusted one withdraws what depends on it.
func (c *companion) refresh() {
	c.registry.Reload()
	settings, loadErr := loadMember()
	c.once("settings", loadErr)
	var recheckErr error
	if errors.Is(loadErr, errMalformed) {
		settings, recheckErr = c.rules.Load().recheck()
		c.once("relay ca_file", recheckErr)
		if recheckErr != nil {
			c.configOK.Store(false)
		}
	} else {
		c.once("relay ca_file", nil)
		c.configOK.Store(loadErr == nil)
	}
	c.apply(settings)
	c.once("listen", c.listen())
	if loadErr == nil {
		key := memberConfigKey(settings, c.registry.Table().TransportIDs())
		if key != c.lastConfigKey {
			c.lastConfigKey = key
			c.configGen.Add(1)
		}
	}
	c.writeStatus()
}

func memberConfigKey(settings *member, peers []string) string {
	relayRaw := ""
	if settings.relay != nil {
		relayRaw = settings.relay.raw
	}
	return fmt.Sprintf("%v|%v|%v|%s|%v", settings.allowDirect, settings.listen, settings.direct, relayRaw, peers)
}

func (c *companion) attachStatus(dir string) {
	w, err := newStatusWriter(dir, memberStatusName)
	if err != nil {
		return
	}
	c.configGen.Store(1)
	w.start(c.writeStatus)
	c.status.Store(w)
	c.node.sec.setOnChange(c.notifyStatus)
	c.node.swarm.Notify(&network.NotifyBundle{
		ConnectedF:    func(network.Network, network.Conn) { c.notifyStatus() },
		DisconnectedF: func(network.Network, network.Conn) { c.notifyStatus() },
	})
	c.writeStatus()
}

func (c *companion) notifyStatus() {
	if w := c.status.Load(); w != nil {
		w.notify()
	}
}

func (c *companion) writeStatus() {
	w := c.status.Load()
	if w == nil {
		return
	}
	c.mu.Lock()
	openExchanges := int64(len(c.exchanges))
	stopping := c.stopping
	c.mu.Unlock()
	r := c.rules.Load()
	var relayID peer.ID
	if r != nil && r.relay != nil {
		relayID = r.relay.id
	}
	conns, total, fullPQC, truncated := c.node.sec.snapshot(func(id peer.ID, detected string) string {
		if relayID != "" && id == relayID {
			return "member-to-relay"
		}
		return detected
	})
	res := statusResources{
		OpenExchanges: newResource(int64Ptr(openExchanges), int64Ptr(maxExchanges), "exchanges"),
	}
	if relayID != "" {
		var reserved int64
		c.link.mu.Lock()
		if c.link.up && c.node.swarm.Connectedness(relayID) == network.Connected {
			reserved = 1
		}
		c.link.mu.Unlock()
		res.Reservations = newResource(int64Ptr(reserved), int64Ptr(1), "reservations")
	}
	w.write(statusSnapshot{
		Mode:                 "member",
		PeerID:               c.node.id.String(),
		ConfigGeneration:     c.configGen.Load(),
		ObservedAt:           time.Now().UTC(),
		Ready:                boolPtr(!stopping && c.configOK.Load()),
		PQC:                  fullPQC,
		ConnectionsTotal:     intPtr(total),
		ConnectionsTruncated: truncated,
		Connections:          conns,
		Resources:            &res,
	})
}

// serve opens one exchange for each local caller.
func (c *companion) serve(ctx context.Context, listener *linkipc.Listener) error {
	opening := make(chan struct{}, maxOpening)
	for {
		opening <- struct{}{}
		caller, err := listener.Accept()
		if ctx.Err() != nil {
			if err == nil {
				_ = caller.Close()
			}
			return nil
		}
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			<-opening
			c.say.linef("warning: accept a local caller: %v", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if !c.work(func() { c.outbound(ctx, caller, sync.OnceFunc(func() { <-opening })) }) {
			_ = caller.Close()
		}
	}
}

// work runs one exchange, unless the companion is stopping.
func (c *companion) work(exchange func()) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopping {
		return false
	}
	c.working.Go(exchange)
	return true
}

// stop ends every exchange and waits for a bounded time.
func (c *companion) stop() {
	c.mu.Lock()
	c.stopping = true
	open := len(c.exchanges)
	for x := range c.exchanges {
		x.cancel(errStopping)
	}
	c.mu.Unlock()
	done := make(chan struct{})
	go func() {
		c.working.Wait()
		close(done)
	}()
	select {
	case <-done:
		c.say.linef("stopped; %d open exchanges were reset", open)
	case <-time.After(shutdownWithin):
		c.say.linef("stopped; some exchanges did not end in %s", shutdownWithin)
	}
}

// begin counts an exchange with id.
func (c *companion) begin(id peer.ID, cancel context.CancelCauseFunc) (*exchange, error) {
	c.mu.Lock()
	if c.stopping {
		c.mu.Unlock()
		return nil, errStopping
	}
	same := 0
	for x := range c.exchanges {
		if x.peer == id {
			same++
		}
	}
	if len(c.exchanges) >= maxExchanges || same >= maxPerPeer {
		c.mu.Unlock()
		return nil, linkipc.RefusalBusy
	}
	x := &exchange{peer: id, cancel: cancel}
	c.exchanges[x] = struct{}{}
	c.mu.Unlock()
	c.notifyStatus()
	return x, nil
}

// routed records the route of x if the rules of this moment allow it.
func (c *companion) routed(x *exchange, via peer.ID) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.rules.Load().allows(x.peer, via) {
		return linkipc.ErrRevoked
	}
	x.via, x.routed = via, true
	return nil
}

func (c *companion) end(x *exchange) {
	c.mu.Lock()
	delete(c.exchanges, x)
	c.mu.Unlock()
	c.notifyStatus()
}

// outbound serves one local adapter that asks for a peer.
func (c *companion) outbound(parent context.Context, caller *linkipc.Pending, opened func()) {
	defer opened()
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	started := time.Now()
	line := "out unknown"
	var conn transport.CapableConn
	var remote network.MuxedStream
	var opening time.Duration
	finish := func() {}
	defer func() { finish() }()
	local, err := caller.Open(ctx, func(openCtx context.Context, req linkipc.Request) error {
		line = "out " + req.Service.String()
		grant, err := c.registry.Outbound(req.Service, req.Binding, cancel)
		if err != nil {
			return err
		}
		finish = grant.Release
		line += " to " + grant.Binding.Host
		id, err := peer.Decode(grant.Binding.TransportID)
		if err != nil {
			return err
		}
		x, err := c.begin(id, cancel)
		if err != nil {
			return err
		}
		finish = func() {
			c.end(x)
			grant.Release()
		}
		var via peer.ID
		conn, via, err = c.connect(openCtx, id)
		if err != nil {
			return err
		}
		line += " " + pathName(via)
		if err := c.routed(x, via); err != nil {
			return err
		}
		remote, err = openStream(openCtx, conn, grant.Binding)
		opening = elapsed(started)
		return err
	})
	opened()
	if conn != nil {
		defer func() { _ = conn.Close() }()
	}
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		c.say.linef("%s: refused after %s: %s", line, elapsed(started), reason(err))
		return
	}
	err = pump(ctx, local, remoteSide{remote})
	_ = local.Close()
	if err == nil {
		err = confirmed(ctx, conn)
	}
	c.say.linef("%s: opened in %s, ended after %s: %s", line, opening, elapsed(started), reason(err))
}

// inbound serves one stream of an authenticated peer with the local adapter
// that listens for the service.
func (c *companion) inbound(service linkipc.Service, remote network.Stream) {
	if !c.work(func() { c.answer(service, remote) }) {
		_ = remote.Reset()
	}
}

func (c *companion) answer(service linkipc.Service, remote network.Stream) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	// The caller's wait began with the stream, before the protocol selection.
	started := remote.Stat().Opened
	id, via := remote.Conn().RemotePeer(), viaRelay(remote.Conn().RemoteMultiaddr())
	line := fmt.Sprintf("in %s from %s %s", service, short(id), pathName(via))
	var opening time.Duration
	deadline := started.Add(openLimit)
	mayRefuse, opened := false, false
	err := func() error {
		if !time.Now().Before(deadline) {
			return linkipc.RefusalExpired
		}
		if err := remote.SetDeadline(deadline); err != nil {
			return err
		}
		mayRefuse = true
		x, err := c.begin(id, cancel)
		if err != nil {
			return err
		}
		defer c.end(x)
		stop := context.AfterFunc(ctx, func() { _ = remote.Reset() })
		link, err := readLink(remote)
		if !stop() {
			return context.Cause(ctx)
		}
		if err != nil {
			return err
		}
		grant, err := c.registry.Inbound(service, id.String(), link, cancel)
		if err != nil {
			return err
		}
		defer grant.Release()
		if err := c.routed(x, via); err != nil {
			return err
		}
		local, err := linkipc.DialService(ctx, grant.Binding, time.Until(deadline))
		if err != nil {
			return err
		}
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			local.Reset()
			return linkipc.RefusalExpired
		}
		mayRefuse = false
		if err := writeOpening(remote, []byte{0}); err != nil {
			local.Reset()
			return err
		}
		if err := remote.SetDeadline(time.Time{}); err != nil {
			local.Reset()
			return err
		}
		opening, opened = elapsed(started), true
		if err := pump(ctx, local, remoteSide{remote}); err != nil {
			return err
		}
		_ = local.Close()
		return confirm(ctx, remote.Conn())
	}()
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		// Reset can discard a queued refusal. Finish the stream normally
		// after the one-byte reply, and never append it to an open exchange.
		if mayRefuse && time.Now().Before(deadline) && writeOpening(remote, []byte{byte(linkipc.RefusalCode(err))}) == nil {
			_ = remote.Close()
		} else {
			_ = remote.Reset()
		}
	} else {
		_ = remote.Close()
	}
	if !opened {
		c.say.linef("%s: refused after %s: %s", line, elapsed(started), reason(err))
		return
	}
	c.say.linef("%s: opened in %s, ended after %s: %s", line, opening, elapsed(started), reason(err))
}

func pathName(via peer.ID) string {
	if via == "" {
		return "directly"
	}
	return "through relay " + short(via)
}
