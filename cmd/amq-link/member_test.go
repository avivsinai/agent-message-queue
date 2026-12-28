//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

// An adapter reaches the adapter of a paired host through both companions:
// bytes cross in both directions and each side learns that the other finished.
// One home serves both ends, because the calling side uses the companion
// socket and the answering side uses the socket of the service.
func TestAdaptersExchangeBytesThroughTwoCompanions(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	nearKey, near := transportIdentity(t)
	farKey, far := transportIdentity(t)
	_, table := bindPeers(t, near, far)
	binding, _ := table.Find(linkipc.Mail, "/srv/project", "host2")

	say := newReporter(t.Output())
	answering, err := newCompanion(farKey, &member{allowDirect: true, listen: []ma.Multiaddr{ma.StringCast("/ip4/127.0.0.1/tcp/0")}}, say)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = answering.node.Close() })
	port := ""
	for _, at := range answering.node.swarm.ListenAddresses() {
		if tcp, err := at.ValueForProtocol(ma.P_TCP); err == nil {
			port = tcp
		}
	}
	calling, err := newCompanion(nearKey, &member{allowDirect: true, direct: map[peer.ID][]string{far: {"127.0.0.1:" + port}}}, say)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = calling.node.Close() })
	companion, err := linkipc.ListenCompanion()
	if err != nil {
		t.Fatal(err)
	}
	mail, err := linkipc.ListenService(linkipc.Mail, binding.RootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = errors.Join(companion.Close(), mail.Close()) })
	serving := make(chan error, 1)
	go func() { serving <- calling.serve(ctx, companion) }()
	answered := make(chan error, 1)
	go func() { answered <- answerWithTheQuestion(ctx, mail) }()

	c, err := linkipc.DialCompanion(ctx, linkipc.Request{Service: linkipc.Mail, Binding: binding.ID, Budget: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	question := bytes.Repeat([]byte("opaque\x00\xff\n"), 20<<10)
	if _, err := c.Write(question); err != nil {
		t.Fatal(err)
	}
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(c)
	if err != nil || !bytes.Equal(got, question) {
		t.Fatalf("answer: %d bytes, %v", len(got), err)
	}
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	// Both exchanges end by themselves before anything is cancelled.
	calling.working.Wait()
	answering.working.Wait()
	cancel()
	_ = companion.Close()
	if err := <-serving; err != nil {
		t.Fatal(err)
	}
}

// bindPeers gives the test a home of its own, whose mail bindings are ids as
// host1, host2 and so on. It returns the link directory.
func bindPeers(t *testing.T, ids ...peer.ID) (string, *linkipc.Table) {
	t.Helper()
	home := socketHome(t)
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".amq", "link")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var pairs []string
	for i, id := range ids {
		pairs = append(pairs, fmt.Sprintf(`{"transport_id":%q,"host":"host%d","root":"/srv/project","root_id":"v1:test:1:1","pairing":"%064d","scope":"project","services":["mail"]}`, id, i+1, i+1))
	}
	bindings := []byte(`{"version":1,"pairs":[` + strings.Join(pairs, ",") + `]}`)
	writeFile(t, filepath.Join(dir, "bindings.json"), bindings)
	table, err := linkipc.ParseBindings(bindings)
	if err != nil {
		t.Fatal(err)
	}
	return dir, table
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// socketHome is short enough for a Unix socket path under any TMPDIR.
func socketHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "link")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func transportIdentity(t *testing.T) (crypto.PrivKey, peer.ID) {
	t.Helper()
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return key, id
}

// answerWithTheQuestion starts its answer only after the question has ended.
func answerWithTheQuestion(ctx context.Context, listener *linkipc.Listener) error {
	caller, err := listener.Accept()
	if err != nil {
		return err
	}
	c, err := caller.Open(ctx, func(context.Context, linkipc.Request) error { return nil })
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	question, err := io.ReadAll(c)
	if err != nil {
		return err
	}
	if _, err := c.Write(question); err != nil {
		return err
	}
	return c.CloseWrite()
}
