//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

// Review found that a relay-only member accepted direct connections, and that
// an open direct exchange went on, after link.json had disappeared.
func TestMissingSettingsAllowNothing(t *testing.T) {
	key, _ := transportIdentity(t)
	_, far := transportIdentity(t)
	dir, _ := bindPeers(t, far)
	path := filepath.Join(dir, settingsName)
	good := fmt.Appendf(nil, `{"version":1,"direct":{%q:["127.0.0.1:4710"]}}`, far)
	writeFile(t, path, good)
	settings, err := loadMember()
	if err != nil {
		t.Fatal(err)
	}
	c, err := newCompanion(key, settings, newReporter(t.Output()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.node.Close() })
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	x, err := c.begin(far, cancel)
	if err != nil {
		t.Fatal(err)
	}
	defer c.end(x)
	if err := c.routed(x, ""); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"missing", "malformed after missing"} {
		c.refresh()
		if !errors.Is(context.Cause(ctx), linkipc.ErrRevoked) {
			t.Errorf("%s: the open exchange goes on", step)
		}
		if c.rules.Load().allows(far, "") || c.gate.accept(ma.StringCast("/ip4/192.0.2.1/tcp/1")) {
			t.Errorf("%s: a direct connection is allowed", step)
		}
		writeFile(t, path, []byte("{"))
	}
	writeFile(t, path, good)
	if c.refresh(); !c.rules.Load().allows(far, "") {
		t.Error("the restored settings are not in force")
	}
}

// Review found that a relay stayed in use after its ca_file had been removed or
// opened to others. Only the relay depends on that file.
func TestLostTrustRootWithdrawsTheRelay(t *testing.T) {
	key, _ := transportIdentity(t)
	_, far := transportIdentity(t)
	_, relay := transportIdentity(t)
	dir, _ := bindPeers(t, far)
	ca, _ := certificate(t)
	settings, root := filepath.Join(dir, settingsName), filepath.Join(dir, "ca.pem")
	good := fmt.Appendf(nil, `{"version":1,"direct":{%q:["127.0.0.1:4710"]},"relay":{"url":"wss://relay.test","tls_name":"relay.test","transport_id":%q,"ca_file":"ca.pem"}}`, far, relay)
	writeFile(t, settings, good)
	writeFile(t, root, ca)
	first, err := loadMember()
	if err != nil {
		t.Fatal(err)
	}
	c, err := newCompanion(key, first, newReporter(t.Output()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.node.Close() })
	for _, step := range []struct {
		name   string
		change func() error
		relay  bool
	}{
		{"malformed", func() error { return os.WriteFile(root, []byte("x"), 0o600) }, true},
		{"missing", func() error { return os.Remove(root) }, false},
		{"malformed after missing", func() error { return os.WriteFile(root, []byte("x"), 0o600) }, false},
		{"restored", func() error { return os.WriteFile(root, ca, 0o600) }, true},
		{"open to others beside malformed settings", func() error {
			return errors.Join(os.Chmod(root, 0o644), os.WriteFile(settings, []byte("{"), 0o600))
		}, false},
	} {
		if err := step.change(); err != nil {
			t.Fatal(err)
		}
		c.refresh()
		if got := c.rules.Load(); (got.relay != nil) != step.relay || !got.allows(far, "") {
			t.Errorf("%s: relay in use %t, want %t; direct allowed %t, want true", step.name, got.relay != nil, step.relay, got.allows(far, ""))
		}
	}

	// Review found that link.json then disappeared without any effect.
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	x, err := c.begin(far, cancel)
	if err != nil {
		t.Fatal(err)
	}
	defer c.end(x)
	if err := errors.Join(c.routed(x, ""), os.Remove(settings)); err != nil {
		t.Fatal(err)
	}
	c.refresh()
	if c.rules.Load().allows(far, "") || !errors.Is(context.Cause(ctx), linkipc.ErrRevoked) {
		t.Errorf("link.json is missing: direct allowed %t, open exchange ended with %v", c.rules.Load().allows(far, ""), context.Cause(ctx))
	}
}

// lateStream has used up its opening time before its service is known.
type lateStream struct {
	network.Stream
	conn lateConn
}

func (s lateStream) Stat() network.Stats {
	return network.Stats{Opened: time.Now().Add(-openLimit)}
}
func (s lateStream) Conn() network.Conn { return s.conn }
func (s lateStream) Reset() error       { return nil }

type lateConn struct {
	network.Conn
	from peer.ID
}

func (c lateConn) RemotePeer() peer.ID           { return c.from }
func (c lateConn) RemoteMultiaddr() ma.Multiaddr { return ma.StringCast("/ip4/192.0.2.1/tcp/1") }

// Review found that the answering side gave the local adapter five new seconds
// after the protocol selection had already used some.
func TestExpiredOpeningDoesNotReachTheAdapter(t *testing.T) {
	key, _ := transportIdentity(t)
	_, far := transportIdentity(t)
	bindPeers(t, far)
	c, err := newCompanion(key, &member{allowDirect: true}, newReporter(t.Output()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.node.Close() })
	mail, err := linkipc.ListenService(linkipc.Mail, "v1:test:1:1")
	if err != nil {
		t.Fatal(err)
	}
	called := make(chan error, 1)
	go func() {
		caller, err := mail.Accept()
		if err == nil {
			_ = caller.Close()
		}
		called <- err
	}()
	c.answer(linkipc.Mail, lateStream{conn: lateConn{from: far}})
	_ = mail.Close()
	if err := <-called; !errors.Is(err, net.ErrClosed) {
		t.Fatalf("the adapter was called: %v", err)
	}
}

// Review found that a refused directory was left with a new key in it, and that
// a request for help was reported as a wrong command line.
func TestCommandLine(t *testing.T) {
	dir := filepath.Join(socketHome(t), "open")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, identityName)
	var out, problems bytes.Buffer
	if code := run(t.Context(), []string{"identity", "--new", "--file", path}, &out, &problems); code != exitcode.ExitError {
		t.Errorf("identity in a shared directory: exit %d, %s", code, &problems)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a key was written: %v", err)
	}
	if code := run(t.Context(), []string{"up", "--help"}, &out, &problems); code != exitcode.ExitSuccess || out.String() != usage {
		t.Errorf("up --help: exit %d, %q", code, &out)
	}
}

// Review found that a truncated opening looked like an unavailable service
// and an unfamiliar refusal looked like a lost connection.
func TestLinkOpeningRefusals(t *testing.T) {
	_, short := readLink(bytes.NewReader([]byte{1, 0, 0, 32, 1, 2}))
	unknown := requestLink(bytes.NewBuffer([]byte{219}), linkipc.LinkID{})
	for _, tc := range []struct {
		err  error
		code linkipc.Refusal
		want string
	}{
		{short, linkipc.RefusalMalformed, "link refused: malformed open request"},
		{unknown, 219, "link refused, unknown code 219"},
	} {
		if code, text := linkipc.RefusalCode(tc.err), reason(tc.err); code != tc.code || text != tc.want {
			t.Errorf("refusal %d: got code %d, %q", tc.code, code, text)
		}
	}
}
