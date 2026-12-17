//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// buildRootArchive writes a real root archive holding the given portable
// entries, returning the archive bytes.
func buildRootArchive(t *testing.T, env, incarnation string, entries map[string][]byte) []byte {
	return buildRootArchiveNamespace(t, env, incarnation, "source", entries)
}

func buildRootArchiveNamespace(t *testing.T, env, incarnation, namespace string, entries map[string][]byte, children ...zapstate.Root) []byte {
	t.Helper()
	mailboxes := map[string]bool{}
	for path := range entries {
		if path == "meta/config.json" {
			continue
		}
		parts := strings.Split(path, "/")
		if len(parts) >= 4 && parts[0] == "agents" {
			mailboxes[parts[1]] = true
		}
	}
	var seats []string
	for seat := range mailboxes {
		seats = append(seats, seat)
	}
	sort.Strings(seats)
	root := zapstate.Root{Key: "base", Namespace: namespace, Mailboxes: seats}
	m := &zapstate.Manifest{Schema: zapstate.Schema, Env: env, Incarnation: incarnation,
		Roots: append([]zapstate.Root{root}, children...)}
	for path, data := range entries {
		e, err := zapstate.Classify(root, path, data)
		if err != nil {
			t.Fatalf("classify %q: %v", path, err)
		}
		m.Entries = append(m.Entries, e)
	}
	sort.Slice(m.Entries, func(i, j int) bool { return m.Entries[i].Path < m.Entries[j].Path })
	var buf bytes.Buffer
	_, err := zapstate.Write(&buf, m, func(e zapstate.Entry) ([]byte, error) {
		return entries[e.Path], nil
	}, zapstate.Classify)
	if err != nil {
		t.Fatalf("write archive: %v", err)
	}
	return buf.Bytes()
}

// TestRealPreparerFreshPlace exercises the real preparer on a fresh destination:
// every incoming portable entry becomes a place op, the plan is canonical, and
// the durable prepared record binds the plan digest.
func TestRealPreparerFreshPlace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	slot := destinationSlot(t)
	slot.Incarnation = "fedcba9876543210fedcba9876543210"
	if err := zapslot.Add(slot); err != nil {
		t.Fatal(err)
	}

	msg, err := (format.Message{Header: format.Header{ID: "one", From: "alice", To: []string{"bob"}, Thread: "work/test", Created: "2026-01-01T00:00:00Z"}, Body: "hi"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	archive := buildRootArchiveNamespace(t, slot.Env, "aabbccddeeff00112233445566778899", "source", map[string][]byte{
		"agents/alice/outbox/sent/one.md": msg,
	}, zapstate.Root{Key: "session/child", Namespace: "source/child", Mailboxes: []string{"bob"}})

	d := newDestination(context.Background(), slot)
	d.withPreparer(newRealPreparer(slot))
	defer func() { _ = d.Close() }()

	tx := "00112233445566778899aabbccddeeff"
	nonce := "ffeeddccbbaa99887766554433221100"
	hello := zaptx.Hello{Proto: 1, Env: slot.Env, Role: zaptx.Source, Tx: tx, SrcSlot: "aabbccddeeff00112233445566778899",
		DstSlot: slot.Incarnation, Epoch: 1, Predecessor: string(bytes.Repeat([]byte("0"), 64)), Nonce: nonce, Versions: versions()}
	if err := d.AuthorizeHello(slot.PeerHostID, hello); err != nil {
		t.Fatalf("authorize: %v", err)
	}

	// Root-only offer: no worktree artifacts, so the worktree builder is a no-op.
	rootSum := sha256.Sum256(archive)
	offer := zaptx.Offer{Tx: tx, Artifacts: []zaptx.Artifact{{Name: "root", Size: int64(len(archive)), SHA256: hex.EncodeToString(rootSum[:])}}}
	manifest, err := json.Marshal(offer.Artifacts)
	if err != nil {
		t.Fatal(err)
	}
	manifestSum := sha256.Sum256(manifest)
	offer.ManifestDigest = hex.EncodeToString(manifestSum[:])
	stream := archive
	if err := d.PreflightOffer(offer); err != nil {
		t.Fatalf("preflight: %v", err)
	}
	if err := d.Offer(offer, bytes.NewReader(stream)); err != nil {
		t.Fatalf("offer: %v", err)
	}
	if _, err := d.Prepared(); err != nil {
		t.Fatalf("prepared: %v", err)
	}

	planBytes, err := os.ReadFile(filepath.Join(slot.Control, "plans", tx+".json"))
	if err != nil {
		t.Fatalf("read plan: %v", err)
	}
	sum := sha256.Sum256(planBytes)
	view, err := zaptx.Read(slot.Root, tx)
	if err != nil {
		t.Fatalf("read journal: %v", err)
	}
	if view.Plan != hex.EncodeToString(sum[:]) {
		t.Fatalf("journaled plan %q != sha256 of plan file %x", view.Plan, sum)
	}
	plan, err := zaptx.DecodePlan(planBytes)
	if err != nil {
		t.Fatalf("decode plan: %v", err)
	}
	if len(plan.Entries) != 1 {
		t.Fatalf("want 1 entry, got %+v", plan.Entries)
	}
	e := plan.Entries[0]
	if e.Op != "place" || e.Target != "agents/alice/outbox/sent/one.md" || e.Prior != "absent" {
		t.Fatalf("unexpected place op: %+v", e)
	}
	if e.Stage != filepath.Join("meta", "zap", tx, "stage", e.Target) {
		t.Fatalf("stage path not root-relative under meta/zap: %q", e.Stage)
	}
	if e.Final == "absent" || e.Final == e.Prior {
		t.Fatalf("place must carry a final digest: %+v", e)
	}
	// The staged bytes must re-digest to the recorded final identity.
	identity, err := fsq.SnapshotDeliveryRoot(slot.Root)
	if err != nil {
		t.Fatal(err)
	}
	b, err := fsq.OpenDeliveryRoot(slot.Root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	got, err := zaptx.DigestPlanPath(b, e.Stage)
	if err != nil {
		t.Fatalf("digest staged: %v", err)
	}
	if got != e.Final {
		t.Fatalf("staged digest %q != plan final %q", got, e.Final)
	}

	// The v0.270.0 two-host walkthrough left inbox/cur missing on first
	// activation, even though the destination had acknowledged the grant.
	mustOK(t, d.Grant(zaptx.Grant{Tx: tx, Epoch: hello.Epoch, GrantHash: zaptx.GrantDigest(tx, d.begin, d.prepared)}))
	_, err = d.Activated(zaptx.Activated{Tx: tx, Epoch: hello.Epoch})
	mustOK(t, err)
	for _, path := range []string{"agents/alice/inbox/cur", "child/agents/bob/inbox/cur"} {
		if info, err := b.Lstat(path); err != nil || !info.IsDir() {
			t.Fatalf("missing mailbox directory %s after activation: %v", path, err)
		}
	}
}

func TestCheckTargetSafetyRejectsNonPortablePaths(t *testing.T) {
	for _, target := range []string{"", ".", "..", "../escape", "/absolute", `agents\\alice/outbox/sent/one.md`} {
		if err := checkTargetSafety(target); err == nil || !strings.Contains(err.Error(), "UNSUPPORTED_LAYOUT") {
			t.Fatalf("target %q error = %v", target, err)
		}
	}
}

func TestStageIncomingBytesStagesSharedBlobPerEntry(t *testing.T) {
	slot := destinationSlot(t)
	identity, err := fsq.SnapshotDeliveryRoot(slot.Root)
	if err != nil {
		t.Fatal(err)
	}
	b, err := fsq.OpenDeliveryRoot(slot.Root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	msg, err := (format.Message{Header: format.Header{ID: "one", From: "alice", To: []string{"bob"}, Thread: "work/shared", Created: "2026-01-01T00:00:00Z"}, Body: "same"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	archive := buildRootArchive(t, slot.Env, "aabbccddeeff00112233445566778899", map[string][]byte{
		"agents/alice/outbox/sent/one.md": msg,
		"agents/alice/inbox/new/one.md":   msg,
	})
	manifest, _, err := zapstate.Read(bytes.NewReader(archive), nil, zapstate.Classify)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "root.tar")
	put(t, path, archive)
	tx := "00112233445566778899aabbccddeeff"
	if err := stageIncomingBytes(b, tx, path, manifest); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"outbox/sent/one.md", "inbox/new/one.md"} {
		data, err := b.ReadRegularNoFollow(filepath.Join("meta", "zap", tx, "stage", "agents/alice", name))
		if err != nil || !bytes.Equal(data, msg) {
			t.Fatalf("staged %s: %v", name, err)
		}
	}
}

func TestVerifyHandoffsUsesExactOrigin(t *testing.T) {
	msg, err := (format.Message{Header: format.Header{ID: "one", From: "alice", To: []string{"bob"}, Thread: "work/test", Created: "2026-01-01T00:00:00Z"}, Body: "hi"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	manifest, _, err := zapstate.Read(bytes.NewReader(buildRootArchive(t, "proj", "aabbccddeeff00112233445566778899", map[string][]byte{"agents/alice/inbox/new/one.md": msg})), nil, zapstate.Classify)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyHandoffs(&zapstate.Manifest{Entries: manifest.Entries, Handoffs: []zapstate.Handoff{{Root: "base", Seat: "alice", ID: "one"}}}); err != nil {
		t.Fatal(err)
	}
	for _, entry := range manifest.Entries {
		entry.Origin.Leaf = "outbox/sent"
		if handoffPresent(&zapstate.Manifest{Entries: []zapstate.Entry{entry}}, zapstate.Handoff{Root: "base", Seat: "alice", ID: "one"}) {
			t.Fatal("accepted a handoff outside inbox/new or inbox/cur")
		}
	}
	for _, h := range []zapstate.Handoff{{Root: "base", Seat: "ali", ID: "one"}, {Root: "base", Seat: "alice", ID: "on"}, {Root: "session/base", Seat: "alice", ID: "one"}} {
		if err := verifyHandoffs(&zapstate.Manifest{Entries: manifest.Entries, Handoffs: []zapstate.Handoff{h}}); err == nil || !strings.Contains(err.Error(), "UNSETTLED_STATE") {
			t.Fatalf("handoff %+v: %v", h, err)
		}
	}
}

func TestBuildRootPlanKeepReplaceDelete(t *testing.T) {
	slot := destinationSlot(t)
	b, err := fsq.OpenDeliveryRoot(slot.Root, mustSnapshot(t, slot.Root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	c, err := fsq.OpenDeliveryRoot(slot.Control, mustSnapshot(t, slot.Control))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	one, err := (format.Message{Header: format.Header{ID: "one", From: "alice", To: []string{"bob"}, Thread: "work/test", Created: "2026-01-01T00:00:00Z"}, Body: "one"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	two, err := (format.Message{Header: format.Header{ID: "two", From: "alice", To: []string{"bob"}, Thread: "work/test", Created: "2026-01-01T00:00:00Z"}, Body: "two"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	changed, err := (format.Message{Header: format.Header{ID: "two", From: "alice", To: []string{"bob"}, Thread: "work/test", Created: "2026-01-01T00:00:00Z"}, Body: "changed"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	three, err := (format.Message{Header: format.Header{ID: "three", From: "alice", To: []string{"bob"}, Thread: "work/test", Created: "2026-01-01T00:00:00Z"}, Body: "three"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(slot.Root, "agents/alice/outbox/sent/one.md"), one)
	put(t, filepath.Join(slot.Root, "agents/alice/outbox/sent/two.md"), two)
	put(t, filepath.Join(slot.Root, "agents/alice/outbox/sent/three.md"), three)
	parked, _, err := zapstate.Read(bytes.NewReader(buildRootArchive(t, slot.Env, "aabbccddeeff00112233445566778899", map[string][]byte{
		"agents/alice/outbox/sent/one.md": one, "agents/alice/outbox/sent/two.md": two, "agents/alice/outbox/sent/three.md": three,
	})), nil, zapstate.Classify)
	if err != nil {
		t.Fatal(err)
	}
	incoming, _, err := zapstate.Read(bytes.NewReader(buildRootArchive(t, slot.Env, "aabbccddeeff00112233445566778899", map[string][]byte{
		"agents/alice/outbox/sent/one.md": one, "agents/alice/outbox/sent/two.md": changed,
	})), nil, zapstate.Classify)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "root.tar")
	put(t, archive, buildRootArchive(t, slot.Env, "aabbccddeeff00112233445566778899", map[string][]byte{
		"agents/alice/outbox/sent/one.md": one, "agents/alice/outbox/sent/two.md": changed,
	}))
	id := prepareIdentity{Tx: "00112233445566778899aabbccddeeff", Digest: strings.Repeat("0", 64), Nonce: strings.Repeat("f", 32), Epoch: 1}
	plan, err := buildRootPlan(b, c, id, parked, incoming, archive)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Entries) != 3 || plan.Entries[0].Op != "keep" || plan.Entries[1].Op != "delete" || plan.Entries[2].Op != "place" || plan.Entries[2].Displaced == "" {
		t.Fatalf("unexpected keep/delete/replace plan: %+v", plan.Entries)
	}
	if _, err := os.Stat(filepath.Join(slot.Root, stageRel(id.Tx, "stage", "agents/alice/outbox/sent/one.md"))); !os.IsNotExist(err) {
		t.Fatalf("unchanged entry was staged: %v", err)
	}
	if plan.Entries[0].Prior != plan.Entries[0].Final || plan.Entries[1].Final != "absent" || plan.Entries[2].Prior == "absent" || plan.Entries[2].Final == "absent" {
		t.Fatalf("incorrect operation identities: %+v", plan.Entries)
	}
}

func TestBuildRootPlanKeepsUnchangedEntryWithoutStaging(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	b, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	data, err := (format.Message{Header: format.Header{ID: "one", From: "alice", To: []string{"bob"}, Thread: "work/test", Created: "2026-01-01T00:00:00Z"}, Body: "same"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	path := "agents/alice/outbox/sent/one.md"
	put(t, filepath.Join(root, path), data)
	archive := buildRootArchive(t, "proj", "aabbccddeeff00112233445566778899", map[string][]byte{path: data})
	incoming, _, err := zapstate.Read(bytes.NewReader(archive), nil, zapstate.Classify)
	if err != nil {
		t.Fatal(err)
	}
	parked := *incoming
	id := prepareIdentity{Tx: "00112233445566778899aabbccddeeff", Digest: strings.Repeat("1", 64), Nonce: strings.Repeat("2", 32), Epoch: 1}
	archivePath := filepath.Join(t.TempDir(), "root.tar")
	put(t, archivePath, archive)
	plan, err := buildRootPlan(b, b, id, &parked, incoming, archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Entries) != 1 || plan.Entries[0].Op != "keep" || plan.Entries[0].Stage != "" || plan.Entries[0].Prior != plan.Entries[0].Final {
		t.Fatalf("kept entry plan = %+v", plan.Entries)
	}
}

func TestPrepareStagedFileDoesNotFollowSymlink(t *testing.T) {
	staging := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(staging, "agents")); err != nil {
		t.Fatal(err)
	}
	err := writeStagedFile(staging, "agents/alice/inbox/new/one.md", []byte("mail"))
	if err == nil {
		t.Fatal("followed a staged parent symlink")
	}
	if _, err := os.Lstat(filepath.Join(outside, "alice")); !os.IsNotExist(err) {
		t.Fatal("created content through a staged symlink")
	}
}
