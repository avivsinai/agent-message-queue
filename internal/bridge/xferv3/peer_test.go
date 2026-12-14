package xferv3

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestStorePeerRoundTrip(t *testing.T) {
	root := t.TempDir()
	host, err := ParseHost("box")
	if err != nil {
		t.Fatal(err)
	}
	allow, err := ParseHandle("grok")
	if err != nil {
		t.Fatal(err)
	}
	var xPublic [32]byte
	xPublic[0] = 0xab
	peer, err := NewPeer(host, []Handle{allow}, xPublic)
	if err != nil {
		t.Fatal(err)
	}
	if err := StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	got, err := LoadPeer(root, host)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pinned.Close() }()
	fromPinned, err := LoadPeerFromDeliveryRoot(pinned, host)
	if err != nil || fromPinned.Host() != got.Host() || fromPinned.X25519Public() != got.X25519Public() {
		t.Fatalf("pinned peer = %+v, %v", fromPinned, err)
	}
	if got.Host().String() != "box" || got.X25519Public() != xPublic {
		t.Fatalf("peer = %+v", got)
	}
	if len(got.AllowIn()) != 1 || got.AllowIn()[0].String() != "grok" || len(fromPinned.AllowIn()) != 1 || fromPinned.AllowIn()[0] != got.AllowIn()[0] {
		t.Fatalf("allow_in = %v, pinned = %v", got.AllowIn(), fromPinned.AllowIn())
	}
	if _, err := LoadPeer(root, mustHost(t, "mac")); !errors.Is(err, ErrNoPeer) {
		t.Fatalf("missing peer = %v, want ErrNoPeer", err)
	}
	// Review found that artificial EOF at the read limit hid trailing junk.
	body := []byte(`{"x25519_public":"` + strings.Repeat("00", 32) + `"}`)
	body = append(body, bytes.Repeat([]byte(" "), maxOfflinePeerBytes+1-len(body))...)
	body = append(body, []byte("junk")...)
	if err := os.WriteFile(filepath.Join(root, "bridge", "peers", "box.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPeerFromDeliveryRoot(pinned, host); err == nil {
		t.Fatal("offline peer read hid junk beyond its byte limit")
	}
	if _, err := LoadPeer(root, host); err == nil {
		t.Fatal("trailing junk accepted")
	}
}

func mustHost(t *testing.T, name string) Host {
	t.Helper()
	host, err := ParseHost(name)
	if err != nil {
		t.Fatal(err)
	}
	return host
}
