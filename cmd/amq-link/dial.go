//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/core/transport"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/client"
	ma "github.com/multiformats/go-multiaddr"
	"github.com/multiformats/go-multistream"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

const (
	// relayAfter is the head start of the direct addresses.
	relayAfter = 250 * time.Millisecond
	// confirmLimit bounds the wait for the peer's sign that it has everything.
	confirmLimit = time.Minute
)

// errUnconfirmed reports an exchange that finished here, while the peer never
// showed that it had read everything.
var errUnconfirmed = errors.New("the peer did not confirm the end")

func protocolOf(s linkipc.Service) protocol.ID {
	return protocol.ID("/amq/" + s.String() + "/1")
}

// attempt dials one route and returns the relay it used, if any.
type attempt func(context.Context) (transport.CapableConn, peer.ID, error)

type attempted struct {
	conn transport.CapableConn
	via  peer.ID
	err  error
}

// race starts every direct attempt at once, and the fallback after a head start
// or as soon as all of them have failed. It returns the first connection after
// every other attempt has ended and is closed.
func race(ctx context.Context, direct []attempt, fallback attempt) (transport.CapableConn, peer.ID, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan attempted, len(direct)+1)
	running := 0
	start := func(try attempt) {
		running++
		go func() {
			conn, via, err := try(ctx)
			results <- attempted{conn, via, err}
		}()
	}
	for _, try := range direct {
		start(try)
	}
	headStart := time.NewTimer(relayAfter)
	defer headStart.Stop()
	var failed error
	for {
		if running == 0 {
			if fallback == nil {
				if failed == nil {
					failed = errRoute
				}
				return nil, "", failed
			}
			start(fallback)
			fallback = nil
		}
		select {
		case <-headStart.C:
			if fallback != nil {
				start(fallback)
				fallback = nil
			}
		case r := <-results:
			running--
			if r.err != nil {
				// What the peer lacks explains more than a later route.
				if securityRefusal(failed) == nil {
					failed = r.err
				}
				continue
			}
			cancel()
			for ; running > 0; running-- {
				if late := <-results; late.err == nil {
					_ = late.conn.Close()
				}
			}
			return r.conn, r.via, nil
		}
	}
}

// connect opens a new connection for one exchange. An exchange never shares
// its connection, so nothing that happens to one reaches another, and a route
// that died during a sleep is never used again.
func (c *companion) connect(ctx context.Context, id peer.ID) (transport.CapableConn, peer.ID, error) {
	rules := c.rules.Load()
	var direct []attempt
	for _, addr := range rules.direct[id] {
		if rules.relayOnly[id] {
			break
		}
		direct = append(direct, func(ctx context.Context) (transport.CapableConn, peer.ID, error) {
			return c.dialDirect(ctx, addr, id)
		})
	}
	var fallback attempt
	if rules.relay != nil {
		fallback = func(ctx context.Context) (transport.CapableConn, peer.ID, error) {
			return c.dialRelay(ctx, id)
		}
	}
	return race(ctx, direct, fallback)
}

func (c *companion) dialDirect(ctx context.Context, addr string, id peer.ID) (transport.CapableConn, peer.ID, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, "", err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, "", err
	}
	var each []attempt
	for _, ip := range ips[:min(len(ips), maxDirect)] {
		each = append(each, func(ctx context.Context) (transport.CapableConn, peer.ID, error) {
			to, err := tcpAddr(ip.Unmap(), port)
			if err != nil {
				return nil, "", err
			}
			conn, err := c.tcp.Dial(ctx, to, id)
			return conn, "", err
		})
	}
	return race(ctx, each, nil)
}

func tcpAddr(ip netip.Addr, port string) (ma.Multiaddr, error) {
	return ma.NewMultiaddr(fmt.Sprintf("/%s/%s/tcp/%s", ipKind(ip), ip, port))
}

func (c *companion) dialRelay(ctx context.Context, id peer.ID) (transport.CapableConn, peer.ID, error) {
	route, err := c.link.ready(ctx, id)
	if err != nil {
		return nil, "", err
	}
	// The circuit's stream outlives this dial, so it follows ctx only until
	// the dial has ended.
	streamCtx, reset := context.WithCancel(context.WithoutCancel(ctx))
	release := context.AfterFunc(ctx, reset)
	// A client joins two dials to one peer, so each dial has its own. It
	// holds no goroutine and is never started or closed.
	circuits, err := client.New(boundHost{c.node.host, streamCtx}, c.node.upgrader)
	if err != nil {
		reset()
		return nil, "", err
	}
	through := route.addr.Encapsulate(ma.StringCast("/p2p/" + route.id.String() + "/p2p-circuit"))
	conn, err := circuits.Dial(ctx, through, id)
	if !release() {
		// The reset ended the dial, so its own error says nothing.
		if err == nil {
			_ = conn.Close()
		}
		err = context.Cause(ctx)
	}
	if err != nil {
		reset()
		return nil, "", err
	}
	return conn, route.id, nil
}

// openStream charges the protocol selection and the peer's admission to
// the local caller's remaining opening budget.
func openStream(ctx context.Context, conn transport.CapableConn, b linkipc.Binding) (network.MuxedStream, error) {
	s, err := conn.OpenStream(ctx)
	if err != nil {
		return nil, err
	}
	release := context.AfterFunc(ctx, func() { _ = s.Reset() })
	if err = multistream.SelectProtoOrFail(protocolOf(b.Service), s); err == nil {
		err = requestLink(s, b.LinkID)
	}
	if !release() {
		err = context.Cause(ctx)
	}
	if err != nil {
		_ = s.Reset()
		return nil, err
	}
	return s, nil
}

// confirmed waits until the peer has read everything. Closing a connection
// drops what is still on its way, and the multiplexer has no sign for a
// finished delivery. So the accepting side opens an empty stream, which arrives
// after all its data, once its own copy has ended.
func confirmed(ctx context.Context, conn transport.CapableConn) error {
	ctx, cancel := context.WithTimeout(ctx, confirmLimit)
	defer cancel()
	release := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer release()
	if _, err := conn.AcceptStream(); err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return errUnconfirmed
	}
	return nil
}

// confirm is the accepting side of confirmed.
func confirm(ctx context.Context, conn network.Conn) error {
	ctx, cancel := context.WithTimeout(network.WithAllowLimitedConn(ctx, "confirm the end"), openLimit)
	defer cancel()
	s, err := conn.NewStream(ctx)
	if err != nil {
		return errUnconfirmed
	}
	return s.Close()
}
