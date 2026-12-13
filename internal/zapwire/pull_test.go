package zapwire

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// pullPair starts an authenticated pipe with the server configured to accept
// the agreed pull request and return a source Hello.
func pullPair(t *testing.T, cfg *ServerConfig) (*Conn, net.Conn, chan error) {
	t.Helper()
	left, right := net.Pipe()
	t.Cleanup(func() { _ = left.Close(); _ = right.Close() })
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
			err = Serve(context.Background(), NewConn(session), mustTestHost(t, "client"), *cfg)
		}
		serverDone <- err
	}()
	session, err := xferv3.Dial(left, clientStatic, serverStatic.Public(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return NewConn(session), left, serverDone
}

func pullHello() zaptx.Hello {
	return zaptx.Hello{
		Proto: 1, Tx: "0123456789abcdef0123456789abcdef", Env: "test",
		SrcSlot: "server-inc", DstSlot: "client-inc", Role: zaptx.Source,
		Epoch: 2, Predecessor: "0000000000000000000000000000000000000000000000000000000000000000",
		Nonce:    "0123456789abcdef0123456789abcdef",
		Versions: map[string]string{"amq": "test", "zap_proto": "1"},
	}
}

func TestPullReversesRolesOnSameConnection(t *testing.T) {
	hello := pullHello()
	sourceServed := make(chan zaptx.Hello, 1)
	peer, _, done := pullPair(t, &ServerConfig{
		Versions: LocalVersions("test"), Peer: "client", Incarnation: "server-inc",
		AuthorizePull: func(host string, pull zaptx.Pull) (zaptx.Hello, error) {
			if host != "client" || pull.Proto != 1 || pull.Env != "test" || pull.DstSlot != "client-inc" {
				return zaptx.Hello{}, zaptx.ErrUnauthorized
			}
			return hello, nil
		},
		SourceServe: func(_ context.Context, _ *Conn, h zaptx.Hello) error {
			sourceServed <- h
			return nil
		},
	})
	got, err := peer.Pull(context.Background(), zaptx.Pull{Proto: 1, Env: "test", DstSlot: "client-inc", Versions: map[string]string{"zap_proto": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Tx != hello.Tx || got.Role != zaptx.Source || got.SrcSlot != "server-inc" || got.DstSlot != "client-inc" {
		t.Fatalf("pull hello = %+v", got)
	}
	// The dialing side is now the destination: answer hello_ok with matching
	// versions, as the ordinary destination exchange does after a source Hello.
	if err := peer.Reply(frameHelloOK, zaptx.HelloOK{Versions: hello.Versions}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("server result = %v, want nil (inline source serve)", err)
	}
	if h := <-sourceServed; h.Tx != hello.Tx {
		t.Fatalf("source serve hello = %+v", h)
	}
}

func TestPullRefusedWithoutCallback(t *testing.T) {
	peer, left, done := pullPair(t, &ServerConfig{Versions: LocalVersions("test"), Peer: "client"})
	_, err := peer.Pull(context.Background(), zaptx.Pull{Proto: 1, Env: "test", DstSlot: "client-inc"})
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != "NOT_AUTHORIZED" {
		t.Fatalf("pull error = %v, want NOT_AUTHORIZED refusal", err)
	}
	_ = left.Close()
	<-done
}

func TestPullRefusedByAuthorization(t *testing.T) {
	peer, left, done := pullPair(t, &ServerConfig{
		Versions: LocalVersions("test"), Peer: "client", Incarnation: "server-inc",
		AuthorizePull: func(string, zaptx.Pull) (zaptx.Hello, error) {
			return zaptx.Hello{}, zaptx.ErrUnauthorized
		},
	})
	_, err := peer.Pull(context.Background(), zaptx.Pull{Proto: 1, Env: "test", DstSlot: "wrong-inc"})
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != "NOT_AUTHORIZED" {
		t.Fatalf("pull error = %v, want NOT_AUTHORIZED refusal", err)
	}
	_ = left.Close()
	<-done
}

func TestPullRejectsMismatchedSourceHello(t *testing.T) {
	hello := pullHello()
	hello.DstSlot = "someone-else"
	peer, left, done := pullPair(t, &ServerConfig{
		Versions: LocalVersions("test"), Peer: "client", Incarnation: "server-inc",
		AuthorizePull: func(string, zaptx.Pull) (zaptx.Hello, error) { return hello, nil },
	})
	_, err := peer.Pull(context.Background(), zaptx.Pull{Proto: 1, Env: "test", DstSlot: "client-inc"})
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != "NOT_AUTHORIZED" {
		t.Fatalf("pull error = %v, want NOT_AUTHORIZED refusal for mismatched hello", err)
	}
	_ = left.Close()
	<-done
}

// TestFrameValuesStable pins the on-wire numbering. A new frame must append
// after frameRefuse; inserting one earlier renumbers existing peers' frames.
func TestFrameValuesStable(t *testing.T) {
	if frameAbort != 31 || frameRefuse != 32 || framePull != 33 {
		t.Fatalf("frame numbering changed: abort=%d refuse=%d pull=%d", frameAbort, frameRefuse, framePull)
	}
}

func TestPullRefusesVersionMismatchBeforeSourceStart(t *testing.T) {
	hello := pullHello()
	started := false
	peer, left, done := pullPair(t, &ServerConfig{
		Versions: LocalVersions("test"), Peer: "client", Incarnation: "server-inc",
		AuthorizePull: func(string, zaptx.Pull) (zaptx.Hello, error) { return hello, nil },
		SourceServe:   func(context.Context, *Conn, zaptx.Hello) error { started = true; return nil },
	})
	if _, err := peer.Pull(context.Background(), zaptx.Pull{Proto: 1, Env: "test", DstSlot: "client-inc"}); err != nil {
		t.Fatal(err)
	}
	// Answer hello_ok with different versions: the server must refuse before
	// starting the source transaction.
	if err := peer.Reply(frameHelloOK, zaptx.HelloOK{Versions: map[string]string{"zap_proto": "999"}}); err != nil {
		t.Fatal(err)
	}
	// Read the server's refusal; the client surfaces the typed code while the
	// server's send returns nil, matching the other serve refusals.
	kind, body, err := peer.ReadRequest()
	if err != nil || kind != frameRefuse {
		t.Fatalf("client read kind=%v err=%v, want frameRefuse", kind, err)
	}
	var refusal Refusal
	if err := decodeJSON(body, &refusal); err != nil || refusal.Code != "VERSION_MISMATCH" {
		t.Fatalf("refusal = %+v err=%v, want VERSION_MISMATCH", refusal, err)
	}
	if err := <-done; err != nil {
		t.Fatalf("server result = %v, want nil after delivering refusal", err)
	}
	if started {
		t.Fatal("source started despite version mismatch")
	}
	_ = left.Close()
}
