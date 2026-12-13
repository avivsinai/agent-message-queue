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
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

// versions returns the local component-version map a hello must carry.
func versions() map[string]string { return zapwire.LocalVersions(version) }

// fakePreparer writes a canonical plan for the tx into <control>/plans and
// returns its digest, recording the staged path it was given. It performs no
// live mutation; it stands in for the real prepare builder so the happy-path
// test can drive the full prepare handler contract.
type fakePreparer struct {
	control string
	staged  string
	plan    []byte
}

func (f *fakePreparer) Prepare(_ context.Context, tx string, staging string, artifacts []zaptx.Artifact) (string, error) {
	if len(artifacts) == 0 {
		return "", errors.New("no artifacts")
	}
	f.staged = staging
	if f.plan == nil {
		f.plan = []byte(`{"tx":"` + tx + `"}`)
	}
	plans := filepath.Join(f.control, "plans")
	if err := os.MkdirAll(plans, 0700); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(plans, tx+".json"), f.plan, 0600); err != nil {
		return "", err
	}
	sum := sha256.Sum256(f.plan)
	return hex.EncodeToString(sum[:]), nil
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

func TestDestinationPrepareHappyPath(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	slot := destinationSlot(t)
	if err := zapslot.Add(slot); err != nil {
		t.Fatal(err)
	}
	preparer := &fakePreparer{control: slot.Control}
	d := newDestination(context.Background(), slot)
	d.withPreparer(preparer)
	defer func() { _ = d.Close() }()

	tx := "00112233445566778899aabbccddeeff"
	nonce := "ffeeddccbbaa99887766554433221100"
	hello := zaptx.Hello{Proto: 1, Env: slot.Env, Role: zaptx.Source, Tx: tx, SrcSlot: "aabbccddeeff00112233445566778899",
		DstSlot: slot.Incarnation, Epoch: 1, Predecessor: string(bytes.Repeat([]byte("0"), 64)), Nonce: nonce, Versions: versions()}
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
	// Offer must not build: the preparer has not run yet.
	if preparer.staged != "" {
		t.Fatal("Offer must not build; prepare starts only on the Prepared request")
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
	// Prepare ran against the private staging dir and wrote the plan.
	if preparer.staged == "" {
		t.Fatal("Prepared did not run the preparer")
	}
	planBytes, err := os.ReadFile(filepath.Join(slot.Control, "plans", tx+".json"))
	if err != nil {
		t.Fatalf("plan not written: %v", err)
	}
	planSum := sha256.Sum256(planBytes)
	wantPlan := hex.EncodeToString(planSum[:])
	// The durable prepared record carries the plan digest.
	view, err := zaptx.Read(slot.Root, tx)
	if err != nil {
		t.Fatalf("read journal: %v", err)
	}
	if view.Plan != wantPlan {
		t.Fatalf("journaled plan %q != sha256 of plan file %q", view.Plan, wantPlan)
	}

	grant := zaptx.Grant{Tx: tx, Epoch: 1, GrantHash: zaptx.GrantDigest(tx, zaptx.Begin{
		Env: hello.Env, SrcSlot: hello.SrcSlot, DstSlot: hello.DstSlot, Epoch: hello.Epoch, Predecessor: hello.Predecessor, Nonce: hello.Nonce,
	}, prepared)}
	if err := d.Grant(grant); err != nil {
		t.Fatalf("grant: %v", err)
	}

	// Activation is csdt.13: the prepare handler refuses, never fakes a success.
	if _, err := d.Activated(zaptx.Activated{Tx: tx, Epoch: 1}); !errors.Is(err, errNotActivated) {
		t.Fatalf("activated must refuse until csdt.13: %v", err)
	}
	if err := d.Ack(tx); !errors.Is(err, errNotActivated) {
		t.Fatalf("ack must refuse until csdt.13: %v", err)
	}

	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// Close preserves the staged evidence for recovery; it does not delete it.
	if _, err := os.Stat(filepath.Join(slot.Control, "receive-"+tx)); err != nil {
		t.Fatalf("Close must preserve staged evidence: %v", err)
	}
}

func TestDestinationReconnectReplaysPendingBegin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	slot := destinationSlot(t)
	if err := zapslot.Add(slot); err != nil {
		t.Fatal(err)
	}
	d := newDestination(context.Background(), slot)
	d.withPreparer(&fakePreparer{control: slot.Control})
	defer func() { _ = d.Close() }()

	tx := "00112233445566778899aabbccddeeff"
	hello := zaptx.Hello{Proto: 1, Env: slot.Env, Role: zaptx.Source, Tx: tx, SrcSlot: "aabbccddeeff00112233445566778899",
		DstSlot: slot.Incarnation, Epoch: 1, Predecessor: string(bytes.Repeat([]byte("0"), 64)), Nonce: "ffeeddccbbaa99887766554433221100", Versions: versions()}
	if err := d.AuthorizeHello(slot.PeerHostID, hello); err != nil {
		t.Fatalf("first authorize: %v", err)
	}
	// Reconnect with the identical hello: the destination has a pending
	// (fenced, non-terminal) transaction. AuthorizedHistory must replay it, not
	// return ErrBusy and not start a second transfer.
	d2 := newDestination(context.Background(), slot)
	d2.withPreparer(&fakePreparer{control: slot.Control})
	defer func() { _ = d2.Close() }()
	if err := d2.AuthorizeHello(slot.PeerHostID, hello); err != nil {
		t.Fatalf("reconnect authorize must replay the pending begin, got: %v", err)
	}
	if d2.tx != tx {
		t.Fatalf("reconnect bound tx %q, want %q", d2.tx, tx)
	}
	// A different transaction id is a second in-flight transfer and must refuse.
	other := hello
	other.Tx = "ffeeddccbbaa99887766554433221100"
	d3 := newDestination(context.Background(), slot)
	d3.withPreparer(&fakePreparer{control: slot.Control})
	defer func() { _ = d3.Close() }()
	if err := d3.AuthorizeHello(slot.PeerHostID, other); err == nil {
		t.Fatal("a second in-flight transaction must be refused")
	}
}

func TestDestinationRefusesWithoutPreparer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	slot := destinationSlot(t)
	if err := zapslot.Add(slot); err != nil {
		t.Fatal(err)
	}
	d := newDestination(context.Background(), slot) // no preparer wired
	defer func() { _ = d.Close() }()

	tx := "00112233445566778899aabbccddeeff"
	hello := zaptx.Hello{Proto: 1, Env: slot.Env, Role: zaptx.Source, Tx: tx, SrcSlot: "aabbccddeeff00112233445566778899",
		DstSlot: slot.Incarnation, Epoch: 1, Predecessor: string(bytes.Repeat([]byte("0"), 64)), Nonce: "ffeeddccbbaa99887766554433221100", Versions: versions()}
	// A nil preparer refuses AuthorizeHello before any mutation.
	if err := d.AuthorizeHello(slot.PeerHostID, hello); err == nil {
		t.Fatal("authorize must refuse before any mutation when no preparer is configured")
	}
}
