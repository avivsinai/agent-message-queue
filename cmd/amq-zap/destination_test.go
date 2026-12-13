//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// fakeInstaller records the staged plan and activation so the happy-path test
// can drive the full handler contract without the (separately owned) real
// installer. It performs no live mutation.
type fakeInstaller struct {
	planned   string
	activated string
	epoch     uint64
}

func (f *fakeInstaller) Plan(_ context.Context, staging string, artifacts []zaptx.Artifact) (uint64, error) {
	f.planned = staging
	if len(artifacts) == 0 {
		return 0, errors.New("no artifacts")
	}
	return f.epoch, nil
}

func (f *fakeInstaller) Activate(_ context.Context, staging string) (uint64, error) {
	f.activated = staging
	return f.epoch, nil
}

func destinationSlot(t *testing.T) zapslot.Slot {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "root")
	workspace := filepath.Join(base, "workspace")
	control := filepath.Join(base, "control")
	for _, p := range []string{root, workspace, control} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	return zapslot.Slot{Version: 1, Env: "proj", Root: root, RootIdentity: identity, Workspace: workspace,
		Control: control, PeerHostID: "hosta", Incarnation: "0123456789abcdef0123456789abcdef", Created: time.Now().UTC()}
}

func offerFor(t *testing.T, tx string, payloads map[string][]byte) (zaptx.Offer, []byte) {
	t.Helper()
	order := []string{"root", "repo-0"}
	var offer zaptx.Offer
	offer.Tx = tx
	var stream []byte
	for _, name := range order {
		data := payloads[name]
		sum := sha256.Sum256(data)
		offer.Artifacts = append(offer.Artifacts, zaptx.Artifact{Name: name, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])})
		stream = append(stream, data...)
	}
	manifest, err := json.Marshal(offer.Artifacts)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(manifest)
	offer.ManifestDigest = hex.EncodeToString(sum[:])
	return offer, stream
}

func TestDestinationHappyPath(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	slot := destinationSlot(t)
	if err := zapslot.Add(slot); err != nil {
		t.Fatal(err)
	}
	install := &fakeInstaller{epoch: 1}
	d := newDestination(context.Background(), slot)
	d.withInstaller(install)
	defer func() { _ = d.Close() }()

	tx := "00112233445566778899aabbccddeeff"
	nonce := "ffeeddccbbaa99887766554433221100"
	hello := zaptx.Hello{Proto: 1, Env: slot.Env, Role: zaptx.Source, Tx: tx, SrcSlot: "aabbccddeeff00112233445566778899",
		DstSlot: slot.Incarnation, Epoch: 1, Predecessor: string(bytes.Repeat([]byte("0"), 64)), Nonce: nonce}
	if err := d.AuthorizeHello(slot.PeerHostID, hello); err != nil {
		t.Fatalf("authorize: %v", err)
	}

	payloads := map[string][]byte{"root": []byte("root-archive-bytes"), "repo-0": []byte("worktree-export-bytes")}
	offer, stream := offerFor(t, tx, payloads)
	if err := d.PreflightOffer(offer); err != nil {
		t.Fatalf("preflight: %v", err)
	}
	if err := d.Offer(offer, bytes.NewReader(stream)); err != nil {
		t.Fatalf("offer: %v", err)
	}

	prepared, err := d.Prepared()
	if err != nil {
		t.Fatalf("prepared: %v", err)
	}
	if prepared.Digest != offer.ManifestDigest {
		t.Fatalf("prepared digest %q != manifest digest %q", prepared.Digest, offer.ManifestDigest)
	}
	if prepared.Nonce == nonce || prepared.Nonce == "" {
		t.Fatalf("prepared nonce must be fresh and differ from begin nonce: %q", prepared.Nonce)
	}

	grant := zaptx.Grant{Tx: tx, Epoch: 1, GrantHash: zaptx.GrantDigest(tx, zaptx.Begin{
		Env: hello.Env, SrcSlot: hello.SrcSlot, DstSlot: hello.DstSlot, Epoch: hello.Epoch, Predecessor: hello.Predecessor, Nonce: hello.Nonce,
	}, prepared)}
	if err := d.Grant(grant); err != nil {
		t.Fatalf("grant: %v", err)
	}

	active, err := d.Activated(zaptx.Activated{Tx: tx, Epoch: 1})
	if err != nil {
		t.Fatalf("activated: %v", err)
	}
	if active.Epoch != 1 || install.activated == "" || install.planned != install.activated {
		t.Fatalf("activation did not install the planned generation: %+v planned=%q activated=%q", active, install.planned, install.activated)
	}
	if err := d.Ack(tx); err != nil {
		t.Fatalf("ack: %v", err)
	}

	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := os.Stat(filepath.Join(slot.Control, "receive-"+tx)); !os.IsNotExist(err) {
		t.Fatalf("staging dir was not cleaned up: %v", err)
	}
}

func TestDestinationRefusesWithoutInstaller(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	slot := destinationSlot(t)
	if err := zapslot.Add(slot); err != nil {
		t.Fatal(err)
	}
	d := newDestination(context.Background(), slot) // no installer wired
	defer func() { _ = d.Close() }()

	tx := "00112233445566778899aabbccddeeff"
	hello := zaptx.Hello{Proto: 1, Env: slot.Env, Role: zaptx.Source, Tx: tx, SrcSlot: "aabbccddeeff00112233445566778899",
		DstSlot: slot.Incarnation, Epoch: 1, Predecessor: string(bytes.Repeat([]byte("0"), 64)), Nonce: "ffeeddccbbaa99887766554433221100"}
	if err := d.AuthorizeHello(slot.PeerHostID, hello); err != nil {
		t.Fatalf("authorize: %v", err)
	}
	offer, _ := offerFor(t, tx, map[string][]byte{"root": []byte("r"), "repo-0": []byte("w")})
	if err := d.PreflightOffer(offer); err == nil {
		t.Fatal("preflight must refuse before offer_ok when no installer is configured")
	}
}
