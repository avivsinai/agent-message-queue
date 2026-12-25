package zapwire

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// pullPair starts an authenticated pipe with the server configured with cfg.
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

// pullConfig returns a server that authorizes the agreed pull and records the
// source Hello it serves inline. pull.Epoch is 1, so the bound Hello epoch is 2.
func pullConfig(hello zaptx.Hello, served chan zaptx.Hello) *ServerConfig {
	versions := map[string]string{"amq": "test", "zap_proto": "1"}
	return &ServerConfig{
		Versions: versions, Peer: "client", Incarnation: "server-inc",
		AuthorizePull: func(host string, pull zaptx.Pull) (zaptx.Hello, error) {
			if host != "client" || pull.Proto != 1 || pull.Env != "test" || pull.DstSlot != "client-inc" || pull.Epoch != 1 {
				return zaptx.Hello{}, zaptx.ErrUnauthorized
			}
			return hello, nil
		},
		SourceServe: func(_ context.Context, _ *Conn, h zaptx.Hello) error {
			if served != nil {
				served <- h
			}
			return nil
		},
	}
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
	served := make(chan zaptx.Hello, 1)
	peer, _, done := pullPair(t, pullConfig(hello, served))
	got, err := peer.Pull(context.Background(), zaptx.Pull{Proto: 1, Env: "test", DstSlot: "client-inc", Epoch: 1, Versions: map[string]string{"amq": "test", "zap_proto": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Tx != hello.Tx || got.Role != zaptx.Source || got.SrcSlot != "server-inc" || got.DstSlot != "client-inc" {
		t.Fatalf("pull hello = %+v", got)
	}
	if got.Epoch != 2 {
		t.Fatalf("pull hello epoch = %d, want destination epoch 1 + 1 = 2", got.Epoch)
	}
	// The destination answers hello_ok with the server's advertised versions.
	if err := peer.Reply(frameHelloOK, zaptx.HelloOK{Versions: map[string]string{"amq": "test", "zap_proto": "1"}}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("server result = %v, want nil (inline source serve)", err)
	}
	if h := <-served; h.Tx != hello.Tx || h.Epoch != 2 {
		t.Fatalf("source serve hello = %+v", h)
	}
}

func TestPullRefusedWithoutCallbacks(t *testing.T) {
	peer, left, done := pullPair(t, &ServerConfig{Versions: LocalVersions("test"), Peer: "client"})
	_, err := peer.Pull(context.Background(), zaptx.Pull{Proto: 1, Env: "test", DstSlot: "client-inc", Epoch: 1, Versions: map[string]string{"amq": "test", "zap_proto": "1"}})
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != "NOT_AUTHORIZED" {
		t.Fatalf("pull error = %v, want NOT_AUTHORIZED refusal", err)
	}
	_ = left.Close()
	<-done
}

// TestPullRefusedByAuthorization exercises the real AuthorizePull callback,
// which rejects a destination slot that does not match the local binding.
func TestPullRefusedByAuthorization(t *testing.T) {
	hello := pullHello()
	peer, left, done := pullPair(t, pullConfig(hello, nil))
	_, err := peer.Pull(context.Background(), zaptx.Pull{Proto: 1, Env: "test", DstSlot: "wrong-inc", Epoch: 1})
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != "NOT_AUTHORIZED" {
		t.Fatalf("pull error = %v, want NOT_AUTHORIZED refusal from AuthorizePull", err)
	}
	_ = left.Close()
	<-done
}

// TestPullRejectsMismatchedSourceHello exercises the real AuthorizePull
// callback returning a Hello whose DstSlot does not match the request; Serve
// must refuse before sending it.
func TestPullRejectsMismatchedSourceHello(t *testing.T) {
	hello := pullHello()
	hello.DstSlot = "someone-else"
	cfg := pullConfig(hello, nil)
	// Bypass the callback's own DstSlot check so the mismatched Hello reaches
	// Serve's consistency check.
	cfg.AuthorizePull = func(string, zaptx.Pull) (zaptx.Hello, error) { return hello, nil }
	peer, left, done := pullPair(t, cfg)
	_, err := peer.Pull(context.Background(), zaptx.Pull{Proto: 1, Env: "test", DstSlot: "client-inc", Epoch: 1, Versions: map[string]string{"amq": "test", "zap_proto": "1"}})
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != "NOT_AUTHORIZED" {
		t.Fatalf("pull error = %v, want NOT_AUTHORIZED refusal for mismatched hello", err)
	}
	_ = left.Close()
	<-done
}

func TestPullRefusesVersionMismatchBeforeSourceStart(t *testing.T) {
	hello := pullHello()
	started := false
	cfg := pullConfig(hello, nil)
	cfg.SourceServe = func(context.Context, *Conn, zaptx.Hello) error { started = true; return nil }
	peer, left, done := pullPair(t, cfg)
	if _, err := peer.Pull(context.Background(), zaptx.Pull{Proto: 1, Env: "test", DstSlot: "client-inc", Epoch: 1, Versions: map[string]string{"amq": "test", "zap_proto": "1"}}); err != nil {
		t.Fatal(err)
	}
	// Answer hello_ok with different versions: the server must refuse before
	// starting the source transaction.
	if err := peer.Reply(frameHelloOK, zaptx.HelloOK{Versions: map[string]string{"zap_proto": "999"}}); err != nil {
		t.Fatal(err)
	}
	// The client surfaces the typed refusal; the server's send returns nil.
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

// TestFrameValuesStable pins the on-wire numbering. A new frame must append
// after frameRefuse; inserting one earlier renumbers existing peers' frames.
func TestFrameValuesStable(t *testing.T) {
	if frameAbort != 31 || frameRefuse != 32 || framePull != 33 || frameProbeTransfers != 34 {
		t.Fatalf("frame numbering changed: abort=%d refuse=%d pull=%d probeTransfers=%d", frameAbort, frameRefuse, framePull, frameProbeTransfers)
	}
}

// TestReviewPullAgreement is the regression for the review finding that
// servePull rewrote the authorized Hello instead of checking agreement: an
// authorized epoch 9 was overwritten to 2 and a mismatched protocol version on
// either side still reached SourceServe. The source Hello must be served
// unchanged and each disagreement must refuse before the source starts.
func TestReviewPullAgreement(t *testing.T) {
	for _, bad := range []string{"epoch", "sourceVersions", "destinationVersions"} {
		t.Run(bad, func(t *testing.T) {
			h := pullHello()
			cfg := pullConfig(h, nil)
			p := zaptx.Pull{Proto: 1, Env: "test", DstSlot: "client-inc", Epoch: 1, Versions: cfg.Versions}
			switch bad {
			case "epoch":
				h.Epoch = 9
			case "sourceVersions":
				h.Versions = map[string]string{"zap_proto": "999"}
			case "destinationVersions":
				p.Versions = map[string]string{"zap_proto": "999"}
			}
			served := make(chan zaptx.Hello, 1)
			cfg = pullConfig(h, served)
			peer, _, done := pullPair(t, cfg)
			got, err := peer.Pull(t.Context(), p)
			if err != nil {
				return // refused before serving, as required
			}
			if err := peer.Reply(frameHelloOK, zaptx.HelloOK{Versions: cfg.Versions}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			select {
			case s := <-served:
				t.Fatalf("source started: authorized epoch %d versions %v, pull versions %v, sent epoch %d, served epoch %d versions %v", h.Epoch, h.Versions, p.Versions, got.Epoch, s.Epoch, s.Versions)
			default:
			}
		})
	}
}

// A refused Prepared used to close the reversed pipe before the source
// could release the destination reservation.
func TestPullPreparedFailureAllowsAbort(t *testing.T) {
	h := pullHello()
	cfg := pullConfig(h, nil)
	cfg.SourceServe = func(ctx context.Context, c *Conn, h zaptx.Hello) error {
		if _, err := c.Prepared(ctx); err == nil {
			return errors.New("expected preparation refusal")
		}
		if err := c.Abort(ctx, h.Tx); err != nil {
			return err
		}
		return c.Reply(frameAck, struct {
			Tx string `json:"tx"`
		}{h.Tx})
	}
	conn, left, done := pullPair(t, cfg)
	got, err := conn.Pull(t.Context(), zaptx.Pull{Proto: 1, Env: h.Env, DstSlot: h.DstSlot, Epoch: 1, Versions: h.Versions})
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("prepare failed")
	var aborted string
	err = conn.ReceivePull(t.Context(), mustTestHost(t, "server"), ServerConfig{
		Peer: "server", Versions: h.Versions,
		AuthorizeHello: func(string, zaptx.Hello) error { return nil },
		Prepared:       func() (zaptx.Prepared, error) { return zaptx.Prepared{}, failure },
		Abort:          func(tx string) error { aborted = tx; return nil },
	}, got)
	_ = left.Close()
	if sourceErr := <-done; sourceErr != nil || (!errors.Is(err, failure) || errors.Is(err, zaptx.ErrConflict)) || aborted != h.Tx {
		t.Fatalf("source=%v destination=%v aborted=%q", sourceErr, err, aborted)
	}
}

// Every failed preparation reached the sender as "prepared transaction does
// not match hello", so nobody there could see that the parked copy was refused.
// A refused pull kept its cause on the source in the same way
// (agent-message-queue-bfgy).
func TestPreparationRefusalNamesItsCauseToTheSender(t *testing.T) {
	const parked = "PARKED_DIVERGED: parked worktree /home/ann/My Work/app differs from the previous seal: PLAN_MISMATCH: worktree content differs at /home/ann/My Work/app"
	for _, tc := range []struct {
		name            string
		offer, prepared error
		pull            error
		tx, want        string
	}{
		{name: "coded cause without its path", prepared: errors.New(parked), want: "PARKED_DIVERGED: on the receiving computer: parked worktree [path on the receiver]: PLAN_MISMATCH: worktree content differs at [path on the receiver]"},
		{name: "several lines", prepared: errors.New("IMPORT_FAILED: cannot fetch\nfatal: '/srv/x'\r\n\x1b[31mred"), want: "IMPORT_FAILED: on the receiving computer: cannot fetch fatal: [path on the receiver]"},
		{name: "long text", prepared: errors.New("IMPORT_FAILED: " + strings.Repeat("\u00e9", 40000)), want: "IMPORT_FAILED: on the receiving computer: " + strings.Repeat("\u00e9", 256) + "..."},
		{name: "refused offer", offer: errors.New(`DIGEST_MISMATCH: artifact "root": got a, want b`), want: `DIGEST_MISMATCH: on the receiving computer: artifact "root": got a, want b; check that both computers run the same amq-zap release`},
		{name: "command output", prepared: errors.New("REPAIR_REQUIRED: cannot inspect /srv/x: exit status 1: fatal: printed; text"), want: "REPAIR_REQUIRED: on the receiving computer: cannot inspect [path on the receiver]: exit status 1"},
		{name: "output of a killed command", prepared: errors.New("IMPORT_FAILED: cannot fetch: signal: killed: printed text"), want: "IMPORT_FAILED: on the receiving computer: cannot fetch: signal: killed"},
		{name: "output of a crashed command", prepared: errors.New("IMPORT_FAILED: cannot fetch: signal: aborted (core dumped): printed text"), want: "IMPORT_FAILED: on the receiving computer: cannot fetch: signal: aborted (core dumped)"},
		{name: "output of a crashed Windows command", prepared: errors.New("IMPORT_FAILED: cannot fetch: exit status 0xc0000005: printed text"), want: "IMPORT_FAILED: on the receiving computer: cannot fetch: exit status 0xc0000005"},
		{name: "uncoded cause", prepared: errors.New("open /home/ann/plan: denied"), want: "PREPARE_FAILED: on the receiving computer: cannot prepare the transfer"},
		// Review: the remedy did not say where to run it, and the path left an open quote.
		{name: "command for this side", prepared: errors.New("UNSETTLED_STATE: agents/a/extensions/remote/replies/m1.json: this answer was not delivered; run amq-remote up --root '/home/ann/My Work/root'; when the answer is delivered, stop amq-remote"), want: "UNSETTLED_STATE: on the receiving computer: agents/a/extensions/remote/replies/m1.json: this answer was not delivered; run amq-remote up --root [path on the receiver]; when the answer is delivered, stop amq-remote"},
		{name: "command for a wake that crashed", prepared: errors.New(`UNSETTLED_STATE: "agents/alice/.wake.lock": if its wake crashed, run amq doctor --root '/home/ann/Ann'\''s Work/.agent-mail' --fix-wake-locks`), want: `UNSETTLED_STATE: on the receiving computer, in its project folder: "agents/alice/.wake.lock": if its wake crashed, run amq doctor --root '.agent-mail' --fix-wake-locks`},
		// Review: the text named the project folder, but the path filter still cut the command.
		{name: "command with an apostrophe and no input", prepared: errors.New(`UNSETTLED_STATE: "agents/alice/.wake.dialog": run amq wake dialog --me alice --root '/home/ann/Ann'\''s Work/(it'\''s)/.agent-mail' close < /dev/null`), want: `UNSETTLED_STATE: on the receiving computer, in its project folder: "agents/alice/.wake.dialog": run amq wake dialog --me alice --root '(it'\''s)/.agent-mail' close < /dev/null`},
		{name: "another transaction", tx: strings.Repeat("9", 32), want: "PROTO_MISMATCH: prepared transaction does not match hello"},
		{name: "pull with an old writer", pull: errors.New("WRITERS_UNRESOLVED: pid 42 (amq-remote up) started before slot registration; let it finish or stop it, then try again"), want: "WRITERS_UNRESOLVED: on the source computer: pid 42 (amq-remote up) started before slot registration; let it finish or stop it, then try again"},
		{name: "pull without a handoff", pull: errors.New(`HANDOFF_MISSING: session/work:other: send a handoff with amq send --root '/home/ann/Ann'\''s Work/.agent-mail/work' --me other --to other --body 'Continue.'`), want: `HANDOFF_MISSING: on the source computer, in its project folder: session/work:other: send a handoff with amq send --root '.agent-mail/work' --me other --to other --body 'Continue.'`},
		{name: "pull without its path", pull: errors.New("WRITERS_ACTIVE: /home/ann/My Work/root; stop amq-remote"), want: "WRITERS_ACTIVE: on the source computer: [path on the source]; stop amq-remote"},
		{name: "pull with a path in the remedy", pull: &zapgate.BindingCopiedError{Root: "/home/ann/My Work/root"}, want: "BINDING_COPIED: on the source computer: [path on the source]; to use it unregistered, delete the binding file [path on the source]"},
		{name: "pull without command output", pull: errors.New("WORKTREE_LIST_FAILED: cannot list worktrees: exit status 128: fatal: printed text"), want: "WORKTREE_LIST_FAILED: on the source computer: cannot list worktrees: exit status 128"},
		{name: "pull with an uncoded cause", pull: errors.New("open /home/ann/plan: denied"), want: "PREPARE_FAILED: on the source computer: cannot start the transfer; a plan on that computer shows the cause"},
		{name: "pull without authorization", pull: errors.New("NOT_AUTHORIZED: check local bridge identity and destination host"), want: "NOT_AUTHORIZED: pull does not match the local source binding"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pullHello()
			var refused error
			cfg := pullConfig(h, nil)
			cfg.Workspace = "/home/ann/Ann's Work"
			cfg.SourceServe = func(ctx context.Context, c *Conn, h zaptx.Hello) error {
				if tc.offer != nil {
					offer := zaptx.Offer{Tx: h.Tx, ManifestDigest: strings.Repeat("d", 64), Artifacts: []zaptx.Artifact{{Name: "root", Size: 1, SHA256: strings.Repeat("e", 64)}}}
					if err := c.Offer(ctx, offer, strings.NewReader("x")); err != nil {
						return err
					}
				}
				_, refused = c.Prepared(ctx)
				return nil
			}
			if tc.pull != nil {
				cfg.AuthorizePull = func(string, zaptx.Pull) (zaptx.Hello, error) { return zaptx.Hello{}, tc.pull }
			}
			conn, left, done := pullPair(t, cfg)
			got, err := conn.Pull(t.Context(), zaptx.Pull{Proto: 1, Env: h.Env, DstSlot: h.DstSlot, Epoch: 1, Versions: h.Versions})
			if tc.pull != nil {
				if err == nil || err.Error() != tc.want {
					t.Fatalf("puller saw %v\nwant %s", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			received := make(chan error, 1)
			go func() {
				received <- conn.ReceivePull(t.Context(), mustTestHost(t, "server"), ServerConfig{
					Peer: "server", Versions: h.Versions, Workspace: "/home/ann/Ann's Work",
					AuthorizeHello: func(string, zaptx.Hello) error { return nil },
					Offer:          func(zaptx.Offer, io.Reader) error { return tc.offer },
					Prepared:       func() (zaptx.Prepared, error) { return zaptx.Prepared{Tx: tc.tx}, tc.prepared },
				}, got)
			}()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			_ = left.Close()
			<-received
			if refused == nil || refused.Error() != tc.want {
				t.Fatalf("sender saw %v\nwant %s", refused, tc.want)
			}
		})
	}
}
