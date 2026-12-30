//go:build darwin || linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/creack/pty"
	"github.com/libp2p/go-libp2p/core/peer"
	libp2ptls "github.com/libp2p/go-libp2p/p2p/security/tls"
	ma "github.com/multiformats/go-multiaddr"
)

// Review of #3185: a failed final read was treated as a clean close,
// allowing the laptop to claim success after the server rolled back.
func TestJoinNeedsCleanCloseAfterReceipt(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  io.Reader
		ok   bool
	}{
		{"clean", strings.NewReader(""), true},
		{"broken", iotest.ErrReader(io.ErrUnexpectedEOF), false},
		{"extra", strings.NewReader("x"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent bytes.Buffer
			remote := struct {
				io.Reader
				io.Writer
			}{io.MultiReader(strings.NewReader("ready\n"), tc.end), &sent}
			err := exchangeFrames(remote, bufio.NewReader(strings.NewReader("offer\nready\n")), io.Discard, false)
			if (err == nil) != tc.ok || sent.String() != "offer\n\x01" {
				t.Fatalf("sent %q, got %v", sent.String(), err)
			}
		})
	}
}

// Build the actual setup helpers. The bridge refuses scripts, test images,
// programs on a relative PATH and helpers of another account.
func buildPairTools(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	// CI run 52785644865: in a full clone Go stamped only the root
	// command with a module version. Use the installer's linker flag for
	// all three binaries and exercise the real companion version check.
	flags := []string{"build", "-ldflags", "-X main.version=" + linkipc.MinimumCompanionVersion, "-o", bin + string(os.PathSeparator)}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, entry := range info.Settings {
			if entry.Key == "-race" && entry.Value == "true" {
				flags = append(flags, "-race")
			}
		}
	}
	for _, step := range []struct {
		dir      string
		packages []string
	}{{"../..", []string{"./cmd/amq", "./cmd/amq-bridge"}}, {".", []string{"."}}} {
		build := exec.CommandContext(t.Context(), "go", append(flags, step.packages...)...)
		build.Dir = step.dir
		if output, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build: %v\n%s", err, output)
		}
	}
	return bin
}

type pairHome struct{ home, bin, link, root string }

func testPairHome(t *testing.T, bin string) pairHome {
	t.Helper()
	home := socketHome(t)
	dir := filepath.Join(home, ".amq", "link")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return pairHome{home, bin, dir, filepath.Join(home, ".agent-mail")}
}

func (h pairHome) cmd(ctx context.Context, name string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, filepath.Join(h.bin, name), args...)
	c.Dir = h.home
	c.Env = []string{"HOME=" + h.home, "PATH=" + h.bin + ":/usr/bin:/bin", "AMQ_NO_UPDATE_CHECK=1", "GORACE=atexit_sleep_ms=0", "NO_PROXY=*"}
	c.WaitDelay = time.Second
	return c
}

func (h pairHome) run(t *testing.T, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	data, err := h.cmd(ctx, name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v: %s", name, args[0], err, data)
	}
	return string(data)
}

type pairTerminal struct {
	file   *os.File
	reader *bufio.Reader
	cmd    *exec.Cmd
}

func (h pairHome) terminal(t *testing.T, args ...string) *pairTerminal {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	cmd := h.cmd(ctx, "amq-bridge", append([]string{"link"}, args...)...)
	f, err := pty.Start(cmd)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = f.Close()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	})
	return &pairTerminal{f, bufio.NewReader(f), cmd}
}

func (p *pairTerminal) until(t *testing.T, suffix string) string {
	t.Helper()
	var buf bytes.Buffer
	for buf.Len() < 32<<10 {
		b, err := p.reader.ReadByte()
		if err != nil {
			before, _, _ := strings.Cut(buf.String(), "amq-join1.")
			t.Fatalf("missing %q: %v: %s", suffix, err, before)
		}
		buf.WriteByte(b)
		if bytes.HasSuffix(buf.Bytes(), []byte(suffix)) {
			return buf.String()
		}
	}
	t.Fatal("oversize terminal response")
	return ""
}

func (p *pairTerminal) send(t *testing.T, s string) {
	t.Helper()
	if _, err := fmt.Fprintln(p.file, s); err != nil {
		t.Fatal(err)
	}
}

func (p *pairTerminal) approve(t *testing.T) {
	t.Helper()
	p.until(t, "Type yes to continue: ")
	p.send(t, "yes")
}

func (p *pairTerminal) finish(t *testing.T, wantSuccess bool) string {
	t.Helper()
	out, _ := io.ReadAll(io.LimitReader(p.reader, 32<<10))
	if err := p.cmd.Wait(); (err == nil) != wantSuccess {
		before, _, _ := strings.Cut(string(out), "amq-join1.")
		t.Fatalf("success=%t, got %v: %s", wantSuccess, err, before)
	}
	return string(out)
}

func pairFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (h pairHome) service(t *testing.T, name string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cmd := h.cmd(ctx, name, args...)
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("%s %s: %s", name, args[0], log.String())
		}
		if strings.Contains(log.String(), "DATA RACE") || strings.Contains(log.String(), "amq-join1.") {
			t.Error("daemon race or credential disclosure")
		}
	})
}

func awaitCondition(t *testing.T, description string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", description)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestOneCommandRelayPairing(t *testing.T) {
	if os.Getenv("AMQ_RELAY_PAIR_LIVE") != "1" {
		t.Skip("set AMQ_RELAY_PAIR_LIVE=1 to build and run both terminals and the local relay")
	}
	bin := buildPairTools(t)
	server := testPairHome(t, bin)
	laptop := testPairHome(t, bin)
	server.run(t, "amq", "init", "--root", server.root, "--agents", "hosted,private")
	id := strings.TrimSpace(server.run(t, "amq-link", "identity", "--new"))
	owner, err := parsePeer(id)
	if err != nil {
		t.Fatal(err)
	}
	relay, route := testRelay(t, defaultRelayLimits(), owner)
	checkRelayTLS(t, route)
	config := *relay.config
	config.issuers = map[peer.ID]bool{owner: true}
	relay.use(&config)
	cert := pairFile(t, filepath.Join(config.dir, config.cert))
	for _, h := range []pairHome{server, laptop} {
		writeFile(t, filepath.Join(h.link, "ca.pem"), cert)
	}
	port, err := route.addr.ValueForProtocol(ma.P_TCP)
	if err != nil {
		t.Fatal(err)
	}
	url := "wss://127.0.0.1:" + port
	open := func(t *testing.T) *pairTerminal {
		return server.terminal(t, "invite", "--project", "example", "--host", "east", "--allow", "hosted", "--laptop", "asker", "--relay", url, "--tls-name", route.name, "--relay-id", route.id.String(), "--ca-file", "ca.pem")
	}
	invite := open(t)
	invite.approve(t)
	invite.until(t, "amq-join1.")
	token := "amq-join1." + strings.TrimSpace(invite.until(t, "\n"))
	// Review of #3185: two invites for this queue could race the first
	// rollback against the second success. Do not issue another token.
	t.Run("one-invitation", func(t *testing.T) {
		second := open(t)
		second.approve(t)
		if out := second.finish(t, false); !strings.Contains(out, "another invitation is open") || strings.Contains(out, "amq-join1.") {
			t.Error("did not reject a concurrent invitation")
		}
	})
	join := laptop.terminal(t, "join", "--host", "west", "--ca-file", "ca.pem")
	join.until(t, "(hidden): ")
	join.send(t, token)
	join.approve(t)
	joined, invited := join.finish(t, true), invite.finish(t, true)
	for _, side := range []struct {
		out    string
		remote pairHome
		host   string
	}{{joined, server, "east"}, {invited, laptop, "west"}} {
		fp := strings.TrimSpace(side.remote.run(t, "amq-bridge", "peer", "line", "--root", side.remote.root, "--fingerprint"))
		if fp == "" || !strings.Contains(side.out, fp) || !strings.Contains(side.out, "amq-bridge link remove --root ") || !strings.Contains(side.out, "--peer "+side.host) || strings.Contains(side.out, token) {
			t.Errorf("missing remote fingerprint or removal instructions for %s, or revealed the invitation", side.host)
		}
	}
	lid, err := parsePeer(strings.TrimSpace(laptop.run(t, "amq-link", "identity")))
	if err != nil {
		t.Fatal(err)
	}
	if relay.members.has(lid) || relay.members.admitted(lid) {
		t.Fatal("pairing changed static admission or granted a disconnected guest")
	}
	var routes linkipc.Routes
	if err := linkipc.DecodeStrict(pairFile(t, filepath.Join(laptop.link, "link.json")), &routes); err != nil || routes.Validate() != nil || !routes.RelayOnly || routes.Relay.URL != url || routes.Relay.TransportID != route.id.String() {
		t.Fatal("laptop did not pin the single outbound relay")
	}
	for _, side := range []struct {
		local       pairHome
		host, allow string
		remote      peer.ID
	}{{server, "west", "hosted", lid}, {laptop, "east", "asker", owner}} {
		b := pairFile(t, filepath.Join(side.local.link, "bindings.json"))
		table, err := linkipc.ParseBindings(b)
		if err != nil {
			t.Fatal(err)
		}
		bound, ok := table.Find(linkipc.Mail, side.local.root, side.host)
		if !ok || bound.TransportID != side.remote.String() || bound.Scope != "example" || bound.Invitation.Relay != route.id.String() || bound.Invitation.Issuer != (side.local == server) {
			t.Fatal("bad recipient binding")
		}
		var allowed struct {
			Allow []string `json:"allow_in"`
		}
		pin := pairFile(t, filepath.Join(side.local.root, "bridge", "peers", side.host+".json"))
		if json.Unmarshal(pin, &allowed) != nil || len(allowed.Allow) != 1 || allowed.Allow[0] != side.allow {
			t.Fatal("recipient set widened")
		}
		if bytes.Contains(b, []byte(token)) || bytes.Contains(pin, []byte(token)) {
			t.Fatal("saved credential")
		}
	}
	// Review: a laptop that could not save its link left a trusted guest on
	// the server. Exercise the lost receipt with a real locked second home.
	unconfirmed := func(t *testing.T, interrupt bool) {
		t.Helper()
		other := testPairHome(t, bin)
		writeFile(t, filepath.Join(other.link, "ca.pem"), cert)
		attempt := server.terminal(t, "invite", "--project", "example", "--allow", "hosted", "--laptop", "asker")
		attempt.approve(t)
		attempt.until(t, "amq-join1.")
		line := "amq-join1." + strings.TrimSpace(attempt.until(t, "\n"))
		guest := other.terminal(t, "join", "--host", "other", "--ca-file", "ca.pem")
		guest.until(t, "(hidden): ")
		guest.send(t, line)
		f, err := os.OpenFile(filepath.Join(other.link, "bindings.lock"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if ok, err := lock.TryLock(f); !ok || err != nil {
			t.Fatal("cannot hold laptop binding lock")
		}
		guest.approve(t)
		if interrupt {
			// Review of #3185: interrupt the server after its commit, while the
			// laptop cannot publish its binding and send the receipt.
			awaitCondition(t, "server commit", func() bool {
				data, err := os.ReadFile(filepath.Join(server.link, "bindings.json"))
				if err != nil {
					return false
				}
				table, err := linkipc.ParseBindings(data)
				if err != nil {
					return false
				}
				_, ok := table.Find(linkipc.Mail, server.root, "other")
				return ok
			})
			if err := attempt.cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
		}
		msg := attempt.finish(t, false)
		guest.finish(t, false)
		for _, name := range []string{"trusted/other", "peers/other.json"} {
			if _, err := os.Lstat(filepath.Join(server.root, "bridge", name)); !os.IsNotExist(err) {
				t.Errorf("unconfirmed trust remains at %s", name)
			}
		}
		table, err := linkipc.ParseBindings(pairFile(t, filepath.Join(server.link, "bindings.json")))
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := table.Find(linkipc.Mail, server.root, "other"); exists {
			t.Error("unconfirmed server link survived")
		}
		if _, exists := table.Find(linkipc.Mail, server.root, "west"); !exists {
			t.Error("existing peer lost")
		}
		if strings.Contains(msg, line) {
			t.Error("server revealed the invitation")
		} else if !strings.Contains(msg, "rolled back") {
			t.Errorf("server did not report rollback: %q", msg)
		}
	}
	t.Run("unconfirmed", func(t *testing.T) { unconfirmed(t, false) })
	t.Run("interrupted", func(t *testing.T) { unconfirmed(t, true) })
	// Reuse the exact token on an already paired laptop. Matching pins must
	// not count as successful redemption.
	replay := laptop.terminal(t, "join")
	replay.until(t, "(hidden): ")
	replay.send(t, token)
	replay.approve(t)
	if out := replay.finish(t, false); strings.Contains(out, token) || !strings.Contains(out, "check who joined") {
		t.Error("missing safe instructions after replay")
	}
	server.service(t, "amq-link", "up")
	awaitCondition(t, "server admits its guest", func() bool { return relay.members.admitted(lid) })
	laptop.service(t, "amq-link", "up")
	awaitCondition(t, "both outbound relay connections", func() bool { return len(relay.node.swarm.ConnsToPeer(lid)) > 0 })
	for _, id := range []peer.ID{owner, lid} {
		conns := relay.node.swarm.ConnsToPeer(id)
		if len(conns) == 0 || conns[0].ConnState().Security != libp2ptls.ID {
			t.Fatal("missing TLS transport")
		}
	}
	server.service(t, "amq-bridge", "up", "--root", server.root, "--link", "--no-self-upgrade")
	var who string
	defer func() {
		if t.Failed() && !strings.Contains(who, "hosted") {
			t.Logf("last agent lookup: %s", who)
		}
	}()
	awaitCondition(t, "paired courier ready and scoped agent lookup", func() bool {
		who = laptop.run(t, "amq", "who", "--root", laptop.root, "--me", "asker", "--all", "--json")
		if strings.Contains(who, "private") {
			t.Fatal("lookup disclosed a seat outside the invitation")
		}
		return strings.Contains(who, "hosted")
	})
	msg := rand.Text()
	laptop.run(t, "amq", "send", "--root", laptop.root, "--me", "asker", "--to", "east/hosted", "--kind", "question", "--body", msg)
	laptop.run(t, "amq-bridge", "sync", "--root", laptop.root, "--link", "--peer", "east")
	if !strings.Contains(server.run(t, "amq", "drain", "--root", server.root, "--me", "hosted", "--include-body"), msg) {
		t.Fatal("paired message did not arrive")
	}
	denied := rand.Text()
	laptop.run(t, "amq", "send", "--root", laptop.root, "--me", "asker", "--to", "east/private", "--kind", "question", "--body", denied)
	laptop.run(t, "amq-bridge", "sync", "--root", laptop.root, "--link", "--peer", "east")
	status, err := laptop.cmd(t.Context(), "amq-bridge", "status", "--root", laptop.root).CombinedOutput()
	if !bytes.Contains(status, []byte("reason=acl")) {
		t.Fatalf("expected an ACL refusal, got %v: %s", err, status)
	}
	if strings.Contains(server.run(t, "amq", "drain", "--root", server.root, "--me", "private", "--include-body"), denied) {
		t.Fatal("unauthorized message arrived")
	}
	// Removing and restoring issuer permission must not wait for the next
	// half-hour reservation renewal or drop unrelated member circuits.
	original := relay.node.swarm.ConnsToPeer(owner)[0]
	relay.use(relay.config)
	awaitCondition(t, "guest withdrawn on opt-out", func() bool {
		return !relay.members.AllowReserve(lid, nil) && len(relay.node.swarm.ConnsToPeer(lid)) == 0
	})
	relay.use(&config)
	awaitCondition(t, "guest restored on opt-in", func() bool { return relay.members.AllowReserve(lid, nil) && len(relay.node.swarm.ConnsToPeer(lid)) > 0 })
	if original.IsClosed() {
		t.Fatal("issuer policy change closed static connection")
	}
	if out := server.run(t, "amq-bridge", "link", "remove", "--root", server.root, "--peer", "west"); !strings.Contains(out, "new invitation") {
		t.Error("unlink did not explain how to invite again")
	}
	awaitCondition(t, "unlink withdraws only the guest", func() bool {
		return !relay.members.AllowReserve(lid, nil) && len(relay.node.swarm.ConnsToPeer(lid)) == 0 && len(relay.node.swarm.ConnsToPeer(owner)) > 0
	})
}
