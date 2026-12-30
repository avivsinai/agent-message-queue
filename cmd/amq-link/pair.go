//go:build darwin || linux

package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"time"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	libp2ptls "github.com/libp2p/go-libp2p/p2p/security/tls"
	ma "github.com/multiformats/go-multiaddr"
	"github.com/multiformats/go-multistream"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

var errPair = errors.New("pairing refused or expired; check the pinned relay, issuer and invitation")

// runPair handles just one foreground exchange with the local bridge. The
// helper never owns a trust decision, daemon, binding or invitation file.
func runPair(ctx context.Context, stdin io.Reader, out io.Writer) error {
	in := bufio.NewReaderSize(stdin, linkipc.PairFrameLimit)
	body, err := linkipc.PairLine(in)
	var req linkipc.PairOpen
	if err != nil || linkipc.DecodeStrict(body, &req) != nil {
		return errPair
	}
	clear(body)
	expires := time.Unix(req.Expires, 0)
	if left := time.Until(expires); left <= 0 || left > linkipc.PairLifetime {
		return errPair
	}
	ctx, cancel := context.WithDeadline(ctx, expires)
	defer cancel()
	dir, err := linkipc.Dir()
	if err != nil {
		return err
	}
	key, local, err := loadIdentity(filepath.Join(dir, identityName))
	if err != nil || local.String() != req.Local {
		return errPair
	}
	settings, err := (memberFile{Version: 1, RelayOnly: true, Relay: &req.Relay}).member()
	if err != nil || settings.relay.loadRoots() != nil || settings.relay.id == local {
		return errPair
	}
	return pairExchange(ctx, settings.relay, req, key, in, out)
}

func pairExchange(ctx context.Context, route *relayRoute, req linkipc.PairOpen, key crypto.PrivKey, in *bufio.Reader, out io.Writer) error {
	// The relay can authenticate the disposable public key before accepting
	// even a join stream. It never sees the guest seed or either offer.
	outer, protocol := key, inviteProtocol
	var expected, temporary peer.ID
	var err error
	if req.Issuer == "" {
		if len(req.GuestSeed) != 0 {
			return errPair
		}
		pub, err := crypto.UnmarshalEd25519PublicKey(req.GuestPublic)
		if err != nil {
			return errPair
		}
		temporary, err = peer.IDFromPublicKey(pub)
		if err != nil {
			return errPair
		}
	} else {
		if len(req.GuestSeed) != ed25519.SeedSize || len(req.GuestPublic) != 0 {
			return errPair
		}
		expected, err = parsePeer(req.Issuer)
		if err != nil || expected == route.id || req.Local == req.Issuer {
			return errPair
		}
		outer, err = crypto.UnmarshalEd25519PrivateKey(ed25519.NewKeyFromSeed(req.GuestSeed))
		clear(req.GuestSeed)
		if err != nil {
			return err
		}
		protocol = joinProtocol
	}
	gate := &gate{
		dial: func(id peer.ID, addr ma.Multiaddr) bool {
			return id == route.id && (addr == nil || addr.Equal(route.addr))
		},
		accept: func(ma.Multiaddr) bool { return false },
		keep: func(way network.Direction, id peer.ID, _ ma.Multiaddr) bool {
			return way == network.DirOutbound && id == route.id
		},
	}
	n, err := newNode(outer, gate, memberLimits(), 1)
	if err != nil {
		return err
	}
	defer func() { _ = n.Close() }()
	var d relayDialer
	if err := d.use(n, route); err != nil {
		return err
	}
	opening, cancel := context.WithTimeout(ctx, openLimit)
	defer cancel()
	conn, err := d.Dial(opening, route.addr, route.id)
	if err != nil {
		return errPair
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	stream, err := conn.OpenStream(opening)
	if err != nil {
		return errPair
	}
	defer func() { _ = stream.Close() }()
	deadline, _ := opening.Deadline()
	_ = stream.SetDeadline(deadline)
	if multistream.SelectProtoOrFail(protocol, stream) != nil {
		return errPair
	}
	if expected == "" {
		if _, err := io.WriteString(stream, temporary.String()); err != nil || readReady(stream) != nil {
			return errPair
		}
		if _, err := fmt.Fprintln(out, linkipc.PairReady); err != nil {
			return err
		}
	}
	_ = stream.SetDeadline(time.Unix(req.Expires, 0))
	remote, id, err := securePair(ctx, pairConn{stream}, key, expected)
	if err != nil {
		return errPair
	}
	defer func() { _ = remote.Close() }()
	_ = remote.SetDeadline(time.Now().Add(pairWithin))
	if _, err := fmt.Fprintln(out, id); err != nil {
		return err
	}
	issuer := expected == ""
	if err := exchangeFrames(remote, in, out, issuer); err != nil {
		return err
	}
	if issuer && remote.CloseWrite() == nil {
		// The receipt already confirmed the laptop's save. Keep the muxer
		// alive until it consumes our TLS close or disconnects. Tearing the
		// session down immediately can reset a successful join.
		var drain [1]byte
		_, _ = remote.Read(drain[:])
	}
	return nil
}

// A muxed stream has no socket addresses. TLS authenticates the transport
// IDs themselves. The issuer learns the authenticated ID before it receives
// the offer, and the joining side requires the exact pin from the invitation.
type pairConn struct{ network.MuxedStream }

func (pairConn) LocalAddr() net.Addr  { return &net.TCPAddr{} }
func (pairConn) RemoteAddr() net.Addr { return &net.TCPAddr{} }

func securePair(ctx context.Context, s net.Conn, key crypto.PrivKey, expected peer.ID) (*tls.Conn, peer.ID, error) {
	identity, err := libp2ptls.NewIdentity(key)
	if err != nil {
		return nil, "", err
	}
	conf, verified := identity.ConfigForPeer(expected)
	conf.CurvePreferences = []tls.CurveID{tls.X25519MLKEM768}
	handshake := tls.Server
	if expected != "" {
		handshake = tls.Client
	}
	c := handshake(s, conf)
	if err := c.HandshakeContext(ctx); err != nil {
		return nil, "", err
	}
	id, err := peer.IDFromPublicKey(<-verified)
	if err != nil || linkipc.CheckTransportID(id.String()) != nil {
		return nil, "", errPair
	}
	return c, id, nil
}

// One request, one response. The final receipt prevents a transport close
// from overtaking the issuer's reply in the multiplexer.
func exchangeFrames(remote io.ReadWriter, in *bufio.Reader, out io.Writer, issuer bool) error {
	peerIn := bufio.NewReaderSize(remote, linkipc.PairFrameLimit)
	send := func() error { return forwardFrame(remote, in) }
	receive := func() error { return forwardFrame(out, peerIn) }
	first, second := send, receive
	if issuer {
		first, second = receive, send
	}
	if err := first(); err != nil {
		return err
	}
	if err := second(); err != nil {
		return err
	}
	if issuer {
		return readReady(peerIn)
	}
	committed, err := linkipc.PairLine(in)
	if err != nil || string(committed) != linkipc.PairReady {
		return errPair
	}
	if _, err := remote.Write([]byte{1}); err != nil {
		return err
	}
	// The authenticated response is complete. Keep the muxer alive until
	// the issuer consumes the receipt and closes its side. There is no next
	// application frame. A second byte stream here is a protocol error.
	var extra [1]byte
	if n, err := peerIn.Read(extra[:]); n != 0 || err != io.EOF { //nolint:errorlint // A wrapped EOF can be a lost session.
		return errPair
	}
	return nil
}

func forwardFrame(dst io.Writer, src *bufio.Reader) error {
	line, err := linkipc.PairLine(src)
	if err != nil {
		return err
	}
	defer clear(line)
	return linkipc.WritePairLine(dst, line)
}
