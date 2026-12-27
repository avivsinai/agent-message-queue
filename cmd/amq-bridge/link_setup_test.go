//go:build darwin || linux

package main

import (
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

// The same two offers give each operator one comparison value. Approving
// them installs the peer's route and pins both services to the full pairing.
func TestLinkSetupConfirmsBothOffers(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	side := func(host, handle, id, address string) (setupChoices, setupLocal, string) {
		t.Helper()
		root := newBridgeRoot(t, handle)
		writeHostID(t, root, host)
		if err := bridge.WriteIdentity(root, testHostKey(host, "1")); err != nil {
			t.Fatal(err)
		}
		state, err := inspectSetupState(root)
		if err != nil {
			t.Fatal(err)
		}
		l := setupLocal{setupState: state, transport: id}
		c := setupChoices{host: host, project: "example", allow: handle, public: []string{address}, routes: linkipc.Routes{Version: 1, Listen: []string{address}}}
		text, err := c.offer(l).encode()
		if err != nil {
			t.Fatal(err)
		}
		return c, l, text
	}
	west, w, wLine := side("west", "asker", "12D3KooWQwz1ySFdZZeEBvy2jPBS4PbWdT2jfGgRDStaT3e7Sb6g", "127.0.0.1:4201")
	east, e, eLine := side("east", "hosted", testTransportID, "127.0.0.1:4202")
	// Use the same deterministic Ed25519 identity as the public west ID.
	dir, err := linkipc.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(testHostKey("west-transport", "1").Private)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, linkipc.IdentityName), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600); err != nil {
		t.Fatal(err)
	}
	w.stamp, err = inspectTransport()
	if err != nil {
		t.Fatal(err)
	}
	toEast, err := west.pair(w, eLine)
	if err != nil {
		t.Fatal(err)
	}
	toWest, err := east.pair(e, wLine)
	if err != nil {
		t.Fatal(err)
	}
	if len(toEast.fingerprint) != xferv3.FingerprintLen || toEast.fingerprint != toWest.fingerprint {
		t.Fatal("comparison differs across the two terminals")
	}
	if err := toEast.apply(); err != nil {
		t.Fatal(err)
	}
	pinned, err := xferv3.LoadPairing(w.root.Path, toEast.line.Host)
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Digest != toEast.line.Digest() || len(pinned.AllowIn) != 1 || pinned.AllowIn[0].String() != "asker" {
		t.Fatal("wrong pairing or incoming recipients")
	}
	table, err := linkipc.ReadBindings()
	if err != nil {
		t.Fatal(err)
	}
	for _, service := range []linkipc.Service{linkipc.Mail, linkipc.Who} {
		b, ok := table.Find(service, "east")
		if !ok || b.Peer != e.transport || b.Scope != "example" || b.RootID != w.root.ID || b.Pairing != hex.EncodeToString(pinned.Digest[:]) {
			t.Fatalf("wrong %s binding", service)
		}
	}
	data, err := linkipc.ReadPrivate(linkipc.SettingsName, linkipc.MaxSettings)
	if err != nil {
		t.Fatal(err)
	}
	var routes linkipc.Routes
	if err := linkipc.DecodeStrict(data, &routes); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(routes.Listen, west.routes.Listen) || !slices.Equal(routes.Direct[e.transport], east.public) {
		t.Fatal("wrong local listener or remote route")
	}
}
