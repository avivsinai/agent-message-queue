//go:build darwin || linux

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/proto"
	libp2ptls "github.com/libp2p/go-libp2p/p2p/security/tls"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
	"github.com/multiformats/go-multistream"
)

// certificate returns a certificate for relay.test that signs itself, and its
// key, both as PEM.
func certificate(t *testing.T) (cert, key []byte) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	form := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"relay.test"}, IsCA: true, BasicConstraintsValid: true,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, form, form, public, private)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret})
}

// testRelay starts a relay on a free loopback port and returns the route to it.
func testRelay(t *testing.T, limits relayLimits, members ...peer.ID) (*relayServer, *relayRoute) {
	t.Helper()
	config := &relayConfig{
		dir: socketHome(t), identity: identityName, cert: "cert.pem", key: "key.pem",
		listen: ma.StringCast("/ip4/127.0.0.1/tcp/0/tls/ws"), members: map[peer.ID]bool{}, limits: limits,
	}
	for _, id := range members {
		config.members[id] = true
	}
	if err := createIdentity(filepath.Join(config.dir, config.identity)); err != nil {
		t.Fatal(err)
	}
	cert, key := certificate(t)
	writeFile(t, filepath.Join(config.dir, config.cert), cert)
	writeFile(t, filepath.Join(config.dir, config.key), key)
	server, err := startRelay(config, newReporter(t.Output()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.close)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(cert)
	return server, &relayRoute{id: server.node.id, addr: server.node.swarm.ListenAddresses()[0], name: "relay.test", roots: roots, raw: "relay"}
}

// atRelay starts a relay-only companion with a reservation at the relay.
func atRelay(t *testing.T, key crypto.PrivKey, route *relayRoute) *companion {
	t.Helper()
	c, err := newCompanion(key, &member{relay: route}, newReporter(t.Output()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.node.Close() })
	if _, err := c.link.reserve(t.Context(), route); err != nil {
		t.Fatal(err)
	}
	c.link.end(route, nil)
	return c
}

// A quiet receiver stayed unreachable for the entire 30-second delivery
// window after a relay outage. Refuse each dial before it opens a socket.
func TestIdleReceiverRetriesAfterRelayOutage(t *testing.T) {
	key, _ := transportIdentity(t)
	_, relay := transportIdentity(t)
	synctest.Test(t, func(t *testing.T) {
		var last time.Time
		block := &gate{dial: func(peer.ID, ma.Multiaddr) bool {
			last = time.Now()
			return false
		}}
		n, err := newNode(key, block, memberLimits(), 4*maxPerPeer)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = n.Close() }()
		l := newRelayLink(n, nil, newReporter(io.Discard))
		l.route = &relayRoute{id: relay, addr: ma.StringCast("/ip4/192.0.2.1/tcp/443/tls/ws")}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); l.run(ctx) }()
		time.Sleep(100 * time.Second)
		cancel()
		<-done
		// Leave time for the sender's 15-second retry and a 5-second exchange.
		if gap := time.Since(last); gap > 10*time.Second {
			t.Fatalf("idle for %v since the last reservation attempt", gap)
		}
	})
}

// Review found eight open circuits at a relay with a limit of two.
func TestRelayLimitsTheCircuitsOfAllMembers(t *testing.T) {
	var keys []crypto.PrivKey
	var ids []peer.ID
	for range 4 {
		key, id := transportIdentity(t)
		keys, ids = append(keys, key), append(ids, id)
	}
	bindPeers(t, ids...)
	limits := defaultRelayLimits()
	limits.Circuits, limits.CircuitsPerMember = 1, 1
	_, route := testRelay(t, limits, ids...)
	var members []*companion
	for _, key := range keys {
		members = append(members, atRelay(t, key, route))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	open, _, err := members[0].connect(ctx, ids[1])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = open.Close() }()
	second, _, err := members[2].connect(ctx, ids[3])
	if err == nil {
		_ = second.Close()
	}
	if got := reason(err); got != "the relay answered RESOURCE_LIMIT_EXCEEDED" {
		t.Fatalf("a second circuit with a limit of one: %s", got)
	}
}

// Review found that a member that never answers the relay held the circuits of
// its callers for as long as it stayed connected.
func TestSilentMemberDoesNotHoldACircuit(t *testing.T) {
	key, id := transportIdentity(t)
	bindPeers(t, id)
	server, route := testRelay(t, defaultRelayLimits(), id)
	silent := atRelay(t, key, route)
	relay := stopHost{server.node.host, 50 * time.Millisecond, server.members}

	silent.node.host.SetStreamHandler(proto.ProtoIDv2Stop, func(s network.Stream) { _, _ = io.Copy(io.Discard, s) })
	s, err := relay.NewStream(t.Context(), id, proto.ProtoIDv2Stop)
	if err != nil {
		t.Fatal(err)
	}
	// The library's own limit.
	_ = s.SetDeadline(time.Now().Add(time.Minute))
	ended := make(chan error, 2)
	go func() {
		_, err := s.Read(make([]byte, 1))
		ended <- err
	}()
	silent.node.swarm.SetStreamHandler(func(s network.Stream) { _, _ = io.Copy(io.Discard, s) })
	go func() {
		_, err := relay.NewStream(t.Context(), id, proto.ProtoIDv2Stop)
		ended <- err
	}()
	for range 2 {
		select {
		case err := <-ended:
			if err == nil {
				t.Error("a silent member opened a circuit")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("the relay still waits for a silent member")
		}
	}
}

// Review found that an opening through the relay that had used up its time was
// reported as a lost connection.
func TestSpentOpeningThroughTheRelayTimesOut(t *testing.T) {
	nearKey, near := transportIdentity(t)
	farKey, far := transportIdentity(t)
	bindPeers(t, near, far)
	server, route := testRelay(t, defaultRelayLimits(), near, far)
	calling, silent := atRelay(t, nearKey, route), atRelay(t, farKey, route)
	hold := func(s network.Stream) { _, _ = io.Copy(io.Discard, s) }
	for _, step := range []struct {
		name string
		node *node
		open func(context.Context) error
	}{
		{"silent member", silent.node, func(ctx context.Context) error {
			_, _, err := calling.connect(ctx, far)
			return err
		}},
		{"silent relay", server.node, func(ctx context.Context) error {
			_, err := calling.link.reserve(ctx, route)
			return err
		}},
	} {
		step.node.swarm.SetStreamHandler(hold)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		if got := reason(step.open(ctx)); got != "timed out" {
			t.Errorf("%s: %s", step.name, got)
		}
		cancel()
	}
}

// Review found that the relay went on with its old certificate, and with new
// reservations, after the certificate file had been removed.
func TestRelayServesNobodyWithoutItsCertificate(t *testing.T) {
	_, id := transportIdentity(t)
	server, _ := testRelay(t, defaultRelayLimits(), id)
	path := filepath.Join(server.config.dir, server.config.cert)
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name   string
		change func() error
		serves bool
	}{
		{"malformed", func() error { return os.WriteFile(path, []byte("x"), 0o600) }, true},
		{"missing", func() error { return os.Remove(path) }, false},
		{"malformed after missing", func() error { return os.WriteFile(path, []byte("x"), 0o600) }, false},
		{"restored", func() error { return os.WriteFile(path, good, 0o600) }, true},
		{"writable by others", func() error { return os.Chmod(path, 0o666) }, false},
	} {
		if err := step.change(); err != nil {
			t.Fatal(err)
		}
		err := server.reload(server.config)
		if got := server.members.AllowReserve(id, nil); got != step.serves || (err == nil) != (step.name == "restored") {
			t.Errorf("%s: serves %t, want %t; reload says %v", step.name, got, step.serves, err)
		}
	}
}

// Review found that every answer of a proxy was reported as a lost connection.
func TestProxyRefusalIsNamed(t *testing.T) {
	key, _ := transportIdentity(t)
	_, relay := transportIdentity(t)
	bindPeers(t)
	route := &relayRoute{id: relay, addr: ma.StringCast("/dns/relay.test/tcp/443/tls/ws"), name: "relay.test", raw: "relay"}
	c, err := newCompanion(key, &member{relay: route}, newReporter(t.Output()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.node.Close() })
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	answers := make(chan string, 4)
	go func() {
		for {
			conn, err := proxy.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Read(make([]byte, 4096))
			_, _ = io.WriteString(conn, <-answers)
			_ = conn.Close()
		}
	}()
	// The environment is read once per process, so the test sets the library's
	// own choice instead.
	system := websocket.DefaultDialer.Proxy
	t.Cleanup(func() { websocket.DefaultDialer.Proxy = system })
	websocket.DefaultDialer.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: proxy.Addr().String()})
	for _, test := range []struct{ status, want string }{
		{"407 Proxy Authentication Required", "the proxy answered Proxy Authentication Required"},
		{"403 ", "the proxy sent an answer without a reason"},
		{"403", "the proxy sent an answer without a reason"},
		{"407 secret text", "connection lost at the configured proxy or behind it"},
	} {
		answers <- fmt.Sprintf("HTTP/1.1 %s\r\nContent-Length: 0\r\n\r\n", test.status)
		_, err := c.link.reserve(t.Context(), route)
		if got := reason(err); got != test.want || strings.Contains(got, "secret") {
			t.Errorf("%q: %s, want %s", test.status, got, test.want)
		}
	}
}

// Issue #3194: behind a proxy on the same computer every member has the same
// address, and the limits for one address locked the other members out.
func TestLoopbackRelayServesMoreMembersThanOneAddress(t *testing.T) {
	var keys []crypto.PrivKey
	var ids []peer.ID
	for range 3 {
		key, id := transportIdentity(t)
		keys, ids = append(keys, key), append(ids, id)
	}
	bindPeers(t, ids...)
	limits := defaultRelayLimits()
	limits.ReservationsPerIP = 1
	server, route := testRelay(t, limits, ids...)
	for _, key := range keys {
		atRelay(t, key, route)
	}
	for _, id := range ids {
		if got := server.node.swarm.Connectedness(id); got != network.Connected {
			t.Errorf("member %s: %s", id, got)
		}
	}
}

// The listen address alone decides the limit for one address.
func TestOnlyALoopbackListenerSharesTheTotalWithOneAddress(t *testing.T) {
	for listen, want := range map[string]int{
		"127.0.0.1:443": 128,
		"[::1]:443":     128,
		"0.0.0.0:443":   32,
		"[::]:443":      32,
		"192.0.2.1:443": 32,
	} {
		addr, err := listenAddr(listen)
		if err != nil {
			t.Fatal(err)
		}
		config := &relayConfig{listen: addr.Encapsulate(ma.StringCast("/tls/ws")), limits: defaultRelayLimits()}
		if got := config.reservationsPerAddress(); got != want {
			t.Errorf("%s: %d reservations, want %d", listen, got, want)
		}
	}
}

func checkRelayTLS(t *testing.T, route *relayRoute) {
	t.Helper()
	_, hostPort, err := manet.DialArgs(route.addr)
	if err != nil {
		t.Fatal(err)
	}

	// Relay outer TLS must reject TLS 1.2 clients.
	tls12Conn, err := tls.Dial("tcp", hostPort, &tls.Config{
		MinVersion: tls.VersionTLS12,
		MaxVersion: tls.VersionTLS12,
		ServerName: route.name,
		RootCAs:    route.roots,
	})
	if err == nil {
		_ = tls12Conn.Close()
		t.Fatal("expected relay TLS 1.2 handshake to be rejected, but it succeeded")
	}

	// It must reject a client with a classical key exchange only.
	classical, err := tls.Dial("tcp", hostPort, &tls.Config{
		CurvePreferences: []tls.CurveID{tls.X25519},
		ServerName:       route.name,
		RootCAs:          route.roots,
	})
	if err == nil {
		_ = classical.Close()
		t.Fatal("the relay accepted a client with X25519 only")
	}

	// Relay outer TLS negotiates TLS 1.3 + X25519MLKEM768.
	tls13Conn, err := tls.Dial("tcp", hostPort, &tls.Config{
		MinVersion: tls.VersionTLS13,
		ServerName: route.name,
		RootCAs:    route.roots,
	})
	if err != nil {
		t.Fatalf("relay TLS 1.3 handshake failed: %v", err)
	}
	st := tls13Conn.ConnectionState()
	_ = tls13Conn.Close()
	if st.Version != tls.VersionTLS13 {
		t.Fatalf("relay TLS version = %#x, want TLS 1.3 (%#x)", st.Version, tls.VersionTLS13)
	}
	if st.CurveID != tls.X25519MLKEM768 {
		t.Fatalf("relay TLS CurveID = %v, want X25519MLKEM768 (%v)", st.CurveID, tls.X25519MLKEM768)
	}
}

func TestRelayAndPeerTransportNegotiatePQC(t *testing.T) {
	aKey, aID := transportIdentity(t)
	bKey, bID := transportIdentity(t)
	bindPeers(t, aID, bID)
	_, route := testRelay(t, defaultRelayLimits(), aID, bID)

	checkRelayTLS(t, route)

	a := atRelay(t, aKey, route)
	conns := a.node.swarm.ConnsToPeer(route.id)
	if len(conns) == 0 {
		t.Fatal("member has no connection to relay")
	}
	if got := conns[0].ConnState().Security; got != libp2ptls.ID {
		t.Fatalf("member->relay security = %q, want %q", got, libp2ptls.ID)
	}

	// A circuit is encrypted from member to member with the same exchange.
	atRelay(t, bKey, route)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	circuit, _, err := a.connect(ctx, bID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = circuit.Close() }()
	if _, total, pqc, _ := a.node.sec.snapshot(nil); total != 2 || pqc != "verified" {
		t.Fatalf("%d connections with post-quantum state %q, want 2 verified", total, pqc)
	}
}

// olderPeer opens its side of conn like a peer with one security protocol, and
// with X25519 alone if that is TLS. It dials the peer that it names.
func olderPeer(ctx context.Context, conn net.Conn, key crypto.PrivKey, offers protocol.ID, dials peer.ID) error {
	handshake := tls.Client
	if dials != "" {
		if err := multistream.SelectProtoOrFail(offers, conn); err != nil {
			return err
		}
	} else {
		handshake = tls.Server
		mux := multistream.NewMultistreamMuxer[protocol.ID]()
		mux.AddHandler(offers, nil)
		if _, _, err := mux.Negotiate(conn); err != nil {
			return err
		}
	}
	identity, err := libp2ptls.NewIdentity(key)
	if err != nil {
		return err
	}
	config, _ := identity.ConfigForPeer(dials)
	config.CurvePreferences = []tls.CurveID{tls.X25519}
	return handshake(conn, config).HandshakeContext(ctx)
}

func TestPeerWithoutPostQuantumTLSIsRefusedWithTheReason(t *testing.T) {
	key, id := transportIdentity(t)
	oldKey, old := transportIdentity(t)
	bindPeers(t, id, old)
	_, route := testRelay(t, defaultRelayLimits(), id, old)
	c := atRelay(t, key, route)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for _, test := range []struct {
		name   string
		offers protocol.ID
		want   error
	}{
		{"only Noise", "/noise", errOldVersion},
		{"only X25519", libp2ptls.ID, errClassicalTLS},
	} {
		t.Run(test.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer func() { _ = conn.Close() }()
				if olderPeer(ctx, conn, oldKey, test.offers, "") == nil {
					_, _ = io.Copy(io.Discard, conn)
				}
			}()
			// The old peer has no place at the relay. That later failure must
			// not hide the reason.
			c.apply(&member{relay: route, allowDirect: true, direct: map[peer.ID][]string{old: {listener.Addr().String()}}})
			conn, _, err := c.connect(ctx, old)
			if err == nil {
				_ = conn.Close()
			}
			if got := reason(err); got != test.want.Error() {
				t.Errorf("dialing it: %s, want %s", got, test.want)
			}

			near, far := net.Pipe()
			addr := ma.StringCast("/ip4/127.0.0.1/tcp/1234")
			scope, err := c.node.limits.OpenConnection(network.DirInbound, false, addr)
			if err != nil {
				t.Fatal(err)
			}
			dialed := make(chan error, 1)
			go func() {
				dialed <- olderPeer(ctx, far, oldKey, test.offers, id)
				_ = far.Close()
			}()
			conn, err = c.node.upgrader.Upgrade(ctx, nil, &pipeManetConn{near, addr}, network.DirInbound, "", scope)
			if err == nil {
				_ = conn.Close()
				t.Fatal("accepted its connection")
			}
			theirs := <-dialed
			if test.offers == libp2ptls.ID {
				if got := reason(err); theirs != nil || got != test.want.Error() {
					t.Errorf("accepting it: %s, want %s; its handshake: %v", got, test.want, theirs)
				}
			} else if !errors.Is(theirs, multistream.ErrNotSupported[protocol.ID]{}) {
				t.Errorf("the offer of %s got %v", test.offers, theirs)
			}
		})
	}
}

// A proxy that ends TLS in front of the relay can lack the key exchange.
func TestRelayAddressWithoutPostQuantumTLSIsNamed(t *testing.T) {
	key, _ := transportIdentity(t)
	_, relay := transportIdentity(t)
	cert, secret := certificate(t)
	pair, err := tls.X509KeyPair(cert, secret)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{pair}, CurvePreferences: []tls.CurveID{tls.X25519},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		_ = conn.(*tls.Conn).Handshake()
		_ = conn.Close()
	}()
	addr, err := manet.FromNetAddr(listener.Addr())
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(cert)
	n, err := newNode(key, nil, memberLimits(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Close() })
	route := &relayRoute{id: relay, addr: addr.Encapsulate(ma.StringCast("/tls/ws")), name: "relay.test", roots: roots}
	var dialer relayDialer
	if err := dialer.use(n, route); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, err = dialer.Dial(ctx, route.addr, route.id)
	if got, want := reason(err), "the server at the relay's address refused the TLS handshake; it must offer TLS 1.3 with X25519MLKEM768"; got != want {
		t.Fatalf("%s, want %s", got, want)
	}
}

type pipeManetConn struct {
	net.Conn
	addr ma.Multiaddr
}

func (c *pipeManetConn) LocalMultiaddr() ma.Multiaddr  { return c.addr }
func (c *pipeManetConn) RemoteMultiaddr() ma.Multiaddr { return c.addr }
