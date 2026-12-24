package zapwire

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/commanddial"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

func TestPinnedPipeOfferAndPrepared(t *testing.T) {
	helloRequest := zaptx.Hello{Proto: 1, Tx: "0123456789abcdef0123456789abcdef", Env: "test", SrcSlot: "local", DstSlot: "remote", Role: zaptx.Source, Epoch: 2, Predecessor: "0000000000000000000000000000000000000000000000000000000000000000", Nonce: "0123456789abcdef0123456789abcdef", Versions: map[string]string{"amq": "test", "zap_proto": "1", "root_schema": zapstate.Schema}}
	pending := zaptx.Begin{Env: helloRequest.Env, SrcSlot: helloRequest.SrcSlot, DstSlot: helloRequest.DstSlot, Peer: "client", Role: zaptx.Destination, Epoch: helloRequest.Epoch, Predecessor: helloRequest.Predecessor, Nonce: helloRequest.Nonce}
	left, right := net.Pipe()
	defer func() { _ = left.Close() }()
	defer func() { _ = right.Close() }()
	_, initiator, err := generateTestKey()
	if err != nil {
		t.Fatal(err)
	}
	_, responder, err := generateTestKey()
	if err != nil {
		t.Fatal(err)
	}
	clientStatic, err := xferv3.StaticFromSeed(initiator.Seed())
	if err != nil {
		t.Fatal(err)
	}
	serverStatic, err := xferv3.StaticFromSeed(responder.Seed())
	if err != nil {
		t.Fatal(err)
	}
	serverDone := make(chan error, 1)
	go func() {
		session, err := xferv3.Accept(right, serverStatic, clientStatic.Public(), rand.Reader)
		if err == nil {
			slot := zaptx.Slot{Env: "test", Local: "remote", Remote: "local", Peer: "client", Role: zaptx.Destination}
			offer := zaptx.Offer{Tx: "0123456789abcdef0123456789abcdef", ManifestDigest: strings.Repeat("a", 64)}
			err = Serve(context.Background(), NewConn(session), mustTestHost(t, "client"), ServerConfig{
				Versions: LocalVersions("test"), Slot: slot,
				History: zaptx.History{Epoch: helloRequest.Epoch - 1, GrantHash: helloRequest.Predecessor, PendingTx: helloRequest.Tx, Pending: &pending},
				AuthorizeHello: func(peer string, request zaptx.Hello) error {
					return zaptx.Authorize(peer, request, slot, zaptx.History{Epoch: helloRequest.Epoch - 1, GrantHash: helloRequest.Predecessor, PendingTx: helloRequest.Tx, Pending: &pending})
				},
				Offer: func(got zaptx.Offer, r io.Reader) error {
					data, err := io.ReadAll(r)
					if err == nil && (!bytes.Equal(data, bytes.Repeat([]byte("x"), 1<<20)) || got.ManifestDigest != offer.ManifestDigest) {
						return errors.New("offer mismatch")
					}
					return err
				},
				Prepared: func() (zaptx.Prepared, error) {
					return zaptx.Prepared{Tx: "0123456789abcdef0123456789abcdef", Digest: offer.ManifestDigest, Nonce: "0123456789abcdef0123456789abcdef"}, nil
				},
				Ack: func(string) error { return nil },
			})
		}
		serverDone <- err
	}()
	session, err := xferv3.Dial(left, clientStatic, serverStatic.Public(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	peer := NewConn(session)
	hello, err := peer.Hello(context.Background(), helloRequest)
	if err != nil || hello.Versions["zap_proto"] != "1" {
		t.Fatalf("hello = %+v, %v", hello, err)
	}
	data := bytes.Repeat([]byte("x"), 1<<20)
	offer := zaptx.Offer{Tx: "0123456789abcdef0123456789abcdef", ManifestDigest: strings.Repeat("a", 64), Artifacts: []zaptx.Artifact{{Name: "root", Size: int64(len(data)), SHA256: strings.Repeat("b", 64)}}}
	if err := peer.Offer(context.Background(), offer, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	prepared, err := peer.Prepared(context.Background())
	if err != nil || prepared.Tx != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("prepared = %+v, %v", prepared, err)
	}
	if err := peer.Ack(context.Background(), "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	_ = left.Close()
	if err := <-serverDone; err != nil && !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
}

func TestServeRefusesTransfersWithoutHandler(t *testing.T) {
	left, right := net.Pipe()
	defer func() { _ = left.Close() }()
	defer func() { _ = right.Close() }()
	_, initiator, err := generateTestKey()
	if err != nil {
		t.Fatal(err)
	}
	_, responder, err := generateTestKey()
	if err != nil {
		t.Fatal(err)
	}
	clientStatic, err := xferv3.StaticFromSeed(initiator.Seed())
	if err != nil {
		t.Fatal(err)
	}
	serverStatic, err := xferv3.StaticFromSeed(responder.Seed())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		session, err := xferv3.Accept(right, serverStatic, clientStatic.Public(), rand.Reader)
		if err == nil {
			err = Serve(context.Background(), NewConn(session), mustTestHost(t, "client"), ServerConfig{
				AuthorizeHello: func(peer string, request zaptx.Hello) error {
					slot := zaptx.Slot{Env: request.Env, Local: request.DstSlot, Remote: request.SrcSlot, Peer: "client", Role: zaptx.Destination}
					return zaptx.Authorize(peer, request, slot, zaptx.History{GrantHash: request.Predecessor})
				},
			})
		}
		done <- err
	}()
	session, err := xferv3.Dial(left, clientStatic, serverStatic.Public(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	request := zaptx.Hello{Proto: Protocol, Tx: strings.Repeat("1", 32), Env: "test", SrcSlot: "local", DstSlot: "remote", Role: zaptx.Source, Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
	conn := NewConn(session)
	if _, err := conn.Hello(context.Background(), request); err != nil {
		t.Fatalf("read-only hello = %v", err)
	}
	_, err = conn.Prepared(context.Background())
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != "NOT_SUPPORTED" || refusal.Line != "this amq-zap does not accept transfers yet" {
		t.Fatalf("transfer refusal = %v", err)
	}
	_ = left.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A16: an Offer refusal must arrive before a synchronous pipe sender writes chunks.
func TestServeRefusesOfferBeforeChunks(t *testing.T) {
	left, right := net.Pipe()
	defer func() { _ = left.Close() }()
	defer func() { _ = right.Close() }()
	_, initiator, err := generateTestKey()
	if err != nil {
		t.Fatal(err)
	}
	_, responder, err := generateTestKey()
	if err != nil {
		t.Fatal(err)
	}
	clientStatic, err := xferv3.StaticFromSeed(initiator.Seed())
	if err != nil {
		t.Fatal(err)
	}
	serverStatic, err := xferv3.StaticFromSeed(responder.Seed())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		session, err := xferv3.Accept(right, serverStatic, clientStatic.Public(), rand.Reader)
		if err == nil {
			err = Serve(context.Background(), NewConn(session), mustTestHost(t, "client"), ServerConfig{
				AuthorizeHello: func(string, zaptx.Hello) error { return nil },
			})
		}
		done <- err
	}()
	session, err := xferv3.Dial(left, clientStatic, serverStatic.Public(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	conn := NewConn(session)
	request := zaptx.Hello{Proto: Protocol, Tx: strings.Repeat("1", 32), Env: "test", SrcSlot: "local", DstSlot: "remote", Role: zaptx.Source, Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
	if _, err := conn.Hello(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	err = conn.Offer(context.Background(), zaptx.Offer{Tx: request.Tx, ManifestDigest: strings.Repeat("d", 64), Artifacts: []zaptx.Artifact{{Name: "root", Size: 1, SHA256: strings.Repeat("e", 64)}}}, strings.NewReader("x"))
	if err == nil || err.Error() != "NOT_SUPPORTED: this amq-zap does not accept transfers yet" {
		t.Fatalf("Offer error = %v", err)
	}
	_ = left.Close()
	<-done
}

// A16: a failed receiver drains the declared artifact before Prepared refuses.
func TestOfferReceiverFailureRefusesPrepared(t *testing.T) {
	left, right := net.Pipe()
	defer func() { _ = left.Close() }()
	defer func() { _ = right.Close() }()
	_, initiator, err := generateTestKey()
	if err != nil {
		t.Fatal(err)
	}
	_, responder, err := generateTestKey()
	if err != nil {
		t.Fatal(err)
	}
	clientStatic, err := xferv3.StaticFromSeed(initiator.Seed())
	if err != nil {
		t.Fatal(err)
	}
	serverStatic, err := xferv3.StaticFromSeed(responder.Seed())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		session, err := xferv3.Accept(right, serverStatic, clientStatic.Public(), rand.Reader)
		if err == nil {
			err = Serve(context.Background(), NewConn(session), mustTestHost(t, "client"), ServerConfig{
				AuthorizeHello: func(string, zaptx.Hello) error { return nil },
				Offer:          func(_ zaptx.Offer, _ io.Reader) error { return errors.New("artifact digest mismatch") },
			})
		}
		done <- err
	}()
	session, err := xferv3.Dial(left, clientStatic, serverStatic.Public(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	conn := NewConn(session)
	request := zaptx.Hello{Proto: Protocol, Tx: strings.Repeat("1", 32), Env: "test", SrcSlot: "local", DstSlot: "remote", Role: zaptx.Source, Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
	if _, err := conn.Hello(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	err = conn.Offer(context.Background(), zaptx.Offer{Tx: request.Tx, ManifestDigest: strings.Repeat("d", 64), Artifacts: []zaptx.Artifact{{Name: "root", Size: 1, SHA256: strings.Repeat("e", 64)}}}, strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Prepared(context.Background())
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != "OFFER_FAILED" || refusal.Line != "on the destination computer: offered artifacts were not accepted" {
		t.Fatalf("Prepared error = %v", err)
	}
	_ = left.Close()
	<-done
}

func generateTestKey() (ed25519.PublicKey, ed25519.PrivateKey, error) {
	return ed25519.GenerateKey(rand.Reader)
}

func mustTestHost(t *testing.T, name string) xferv3.Host {
	t.Helper()
	host, err := xferv3.ParseHost(name)
	if err != nil {
		t.Fatal(err)
	}
	return host
}

func TestDialRequiresPinnedPeer(t *testing.T) {
	root := t.TempDir()
	key, err := bridge.GenerateHostKey("test")
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.WriteIdentity(root, key); err != nil {
		t.Fatal(err)
	}
	err = Dial(context.Background(), commanddial.Config{Argv: []string{"unused"}}, nil, root, "missing", nil)
	if err == nil || !strings.Contains(err.Error(), "PEER_NOT_PINNED") || !strings.Contains(err.Error(), "--confirm-fingerprint") {
		t.Fatalf("unpinned peer error = %v", err)
	}
}
