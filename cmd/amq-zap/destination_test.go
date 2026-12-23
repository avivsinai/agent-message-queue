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

// fakePreparer writes a minimal two-field fixture ({tx,nonce}) to
// <control>/plans/<tx>.json and returns its digest, recording the staged path
// it was given. It performs no live mutation and is not a real canonical plan;
// it stands in for the prepare builder so tests can drive the handler contract.
type fakePreparer struct {
	control string
	staged  string
	plan    []byte
}

func (f *fakePreparer) Prepare(_ context.Context, id prepareIdentity, staging string, artifacts []zaptx.Artifact) (string, error) {
	if len(artifacts) == 0 {
		return "", errors.New("no artifacts")
	}
	if id.Nonce == "" || id.Epoch == 0 || id.Digest == "" {
		return "", errors.New("preparer must receive the once-generated nonce, digest and epoch before writing the plan")
	}
	f.staged = staging
	if f.plan == nil {
		plan, err := zaptx.MarshalPlan(zaptx.Plan{Version: zaptx.PlanVersion, Tx: id.Tx, Digest: id.Digest, Nonce: id.Nonce, Epoch: id.Epoch, Entries: []zaptx.PlanEntry{}, Worktrees: []zaptx.PlanWorktree{}})
		if err != nil {
			return "", err
		}
		f.plan = plan
	}
	plans := filepath.Join(f.control, "plans")
	if err := os.MkdirAll(plans, 0700); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(plans, id.Tx+".json"), f.plan, 0600); err != nil {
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
	offer.Artifacts[1].RepoID = "project"
	offer.Artifacts[1].Worktrees = []zaptx.WorktreeBinding{{EntryID: "123456789abc", Path: "trees/main"}}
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

	if err := d.Close(); err != nil {
		t.Fatalf("close prepared destination: %v", err)
	}
	// An in-flight offer stays durable across disconnect and reconnect.
	if _, err := os.Stat(filepath.Join(slot.Control, "receive-"+tx)); err != nil {
		t.Fatalf("Close must preserve staged evidence: %v", err)
	}
	d = newDestination(context.Background(), slot)
	d.withPreparer(preparer)
	if err := d.AuthorizeHello(slot.PeerHostID, hello); err != nil {
		t.Fatalf("reauthorize prepared destination: %v", err)
	}
	grant := zaptx.Grant{Tx: tx, Epoch: 1, GrantHash: zaptx.GrantDigest(tx, zaptx.Begin{
		Env: hello.Env, SrcSlot: hello.SrcSlot, DstSlot: hello.DstSlot, Epoch: hello.Epoch, Predecessor: hello.Predecessor, Nonce: hello.Nonce,
	}, prepared)}
	if err := d.Grant(grant); err != nil {
		t.Fatalf("grant: %v", err)
	}

	if _, err := d.Activated(zaptx.Activated{Tx: tx, Epoch: 1}); err != nil {
		t.Fatalf("activated: %v", err)
	}
	if err := d.Ack(tx); err != nil {
		t.Fatalf("ack: %v", err)
	}

	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// Close preserves an in-flight offer for recovery. Activation already
	// removed the consumed offer after installation and gate activation.
	if _, err := os.Stat(filepath.Join(slot.Control, "receive-"+tx)); !os.IsNotExist(err) {
		t.Fatalf("activated receive copy remains: %v", err)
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

// prepareDestination drives a destination through authorize, offer and prepare,
// returning the handler, the preparer, the hello and the prepared record.
func prepareDestination(t *testing.T) (*destination, *fakePreparer, zaptx.Hello, zaptx.Prepared) {
	t.Helper()
	slot := destinationSlot(t)
	if err := zapslot.Add(slot); err != nil {
		t.Fatal(err)
	}
	preparer := &fakePreparer{control: slot.Control}
	d := newDestination(context.Background(), slot)
	d.withPreparer(preparer)
	tx := "00112233445566778899aabbccddeeff"
	hello := zaptx.Hello{Proto: 1, Env: slot.Env, Role: zaptx.Source, Tx: tx, SrcSlot: "aabbccddeeff00112233445566778899",
		DstSlot: slot.Incarnation, Epoch: 1, Predecessor: string(bytes.Repeat([]byte("0"), 64)), Nonce: "ffeeddccbbaa99887766554433221100", Versions: versions()}
	if err := d.AuthorizeHello(slot.PeerHostID, hello); err != nil {
		t.Fatalf("authorize: %v", err)
	}
	offer, stream := offerFor(t, tx, map[string][]byte{"root": []byte("root-archive-bytes"), "repo-0": []byte("worktree-export-bytes")})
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
	return d, preparer, hello, prepared
}

// A duplicate Prepared on the same handler returns the durable prepared record
// without rebuilding, minting a new nonce, or overwriting the plan.
func TestDestinationDuplicatePreparedIsIdempotent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, preparer, _, prepared := prepareDestination(t)
	defer func() { _ = d.Close() }()

	firstPlan, err := os.ReadFile(filepath.Join(d.slot.Control, "plans", d.tx+".json"))
	if err != nil {
		t.Fatal(err)
	}
	stagedAfterFirst := preparer.staged

	again, err := d.Prepared()
	if err != nil {
		t.Fatalf("duplicate prepared: %v", err)
	}
	if again.Nonce != prepared.Nonce || again.Digest != prepared.Digest {
		t.Fatalf("duplicate prepared minted new evidence: first %+v, second %+v", prepared, again)
	}
	if preparer.staged != stagedAfterFirst {
		t.Fatal("duplicate Prepared must not rebuild")
	}
	secondPlan, err := os.ReadFile(filepath.Join(d.slot.Control, "plans", d.tx+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(firstPlan, secondPlan) {
		t.Fatal("duplicate Prepared must not overwrite the plan")
	}
}

// A fresh destination handler replaying the same hello after prepared must
// restore the durable prepared evidence and accept the original valid Grant.
func TestDestinationFreshHandlerAcceptsOriginalGrant(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, _, hello, prepared := prepareDestination(t)
	slot := d.slot
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	grant := zaptx.Grant{Tx: hello.Tx, Epoch: hello.Epoch, GrantHash: zaptx.GrantDigest(hello.Tx, zaptx.Begin{
		Env: hello.Env, SrcSlot: hello.SrcSlot, DstSlot: hello.DstSlot, Epoch: hello.Epoch, Predecessor: hello.Predecessor, Nonce: hello.Nonce,
	}, prepared)}

	fresh := newDestination(context.Background(), slot)
	fresh.withPreparer(&fakePreparer{control: slot.Control})
	defer func() { _ = fresh.Close() }()
	if err := fresh.AuthorizeHello(slot.PeerHostID, hello); err != nil {
		t.Fatalf("fresh authorize: %v", err)
	}
	if fresh.prepared.Nonce != prepared.Nonce {
		t.Fatalf("fresh handler did not restore prepared nonce: got %q want %q", fresh.prepared.Nonce, prepared.Nonce)
	}
	// A lost prepare response left the source sealed and repeating the offer.
	offer, stream := offerFor(t, hello.Tx, map[string][]byte{"root": []byte("root-archive-bytes"), "repo-0": []byte("worktree-export-bytes")})
	mustOK(t, fresh.Offer(offer, bytes.NewReader(stream)))
	replay, err := fresh.Prepared()
	mustOK(t, err)
	if replay != prepared || fresh.staging != nil {
		t.Fatal("duplicate offer replaced prepared evidence")
	}
	if err := fresh.Grant(grant); err != nil {
		t.Fatalf("fresh handler must accept the original valid grant: %v", err)
	}
	// A duplicate grant replay (a lost grant reply) must be accepted
	// idempotently, not block recovery with a conflict.
	if err := fresh.Grant(grant); err != nil {
		t.Fatalf("duplicate grant replay must be accepted: %v", err)
	}
}

// After an abort the durable phase is terminal: Prepared must refuse rather
// than rebuild from a stale in-memory phase, on the same handler and on a fresh
// handler that replays the hello.
func TestDestinationPreparedRefusesAfterAbort(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, _, hello, _ := prepareDestination(t)
	slot := d.slot
	if err := d.Abort(hello.Tx); err != nil {
		t.Fatalf("abort: %v", err)
	}
	if _, err := d.Prepared(); err == nil {
		t.Fatal("Prepared must refuse after abort, not rebuild from a stale cached phase")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	fresh := newDestination(context.Background(), slot)
	fresh.withPreparer(&fakePreparer{control: slot.Control})
	defer func() { _ = fresh.Close() }()
	if err := fresh.AuthorizeHello(slot.PeerHostID, hello); err != nil {
		t.Fatalf("fresh authorize: %v", err)
	}
	if _, err := fresh.Prepared(); err == nil {
		t.Fatal("fresh handler must refuse Prepared after abort")
	}
}

// PreflightOffer must refuse a missing or wrong manifest digest before offer_ok.
func TestDestinationPreflightRequiresManifestDigest(t *testing.T) {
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
		t.Fatalf("authorize: %v", err)
	}
	offer, _ := offerFor(t, tx, map[string][]byte{"root": []byte("root-archive-bytes"), "repo-0": []byte("worktree-export-bytes")})
	offer.ManifestDigest = ""
	if err := d.PreflightOffer(offer); err == nil {
		t.Fatal("preflight must refuse an empty manifest digest")
	}
	offer.ManifestDigest = string(bytes.Repeat([]byte("0"), 64))
	if err := d.PreflightOffer(offer); err == nil {
		t.Fatal("preflight must refuse a mismatched manifest digest")
	}
}
