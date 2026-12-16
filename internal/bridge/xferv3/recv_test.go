package xferv3

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestFileIdempotentAcrossRelock(t *testing.T) {
	root, snap, localKey, signed, payload := setupRecv(t, "m-replay")
	first, err := File(root, snap, signed, payload, localKey)
	if err != nil {
		t.Fatalf("first file: %v", err)
	}
	if err := VerifyReceipt(localKey.Public().(ed25519.PublicKey), first); err != nil {
		t.Fatal(err)
	}
	again, err := File(root, snap, signed, payload, localKey)
	if err != nil {
		t.Fatalf("replay file: %v", err)
	}
	if again.Receipt().ID() != first.Receipt().ID() {
		t.Fatalf("receipt id changed")
	}
	got := inboxFiles(t, root, "grok")
	if len(got) != 1 {
		t.Fatalf("filings = %d, want 1", len(got))
	}
}

func TestLocalizeHeaderStripsRemoteRoutingMetadata(t *testing.T) {
	message := format.Message{Header: format.Header{
		Schema: 1, ID: "remote", From: "claude", To: []string{"hostb/grok"},
		Thread: "p2p/claude__grok", Created: "2026-12-10T14:00:00Z",
		ReplyTo: "claude@foreign", ReplyProject: "foreign", FromProject: "foreign",
	}}
	payload, err := message.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	stamped, err := localizeHeader(payload, mustHost(t, "mac"), mustHandle(t, "claude"), "grok")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := format.ParseMessage(stamped)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Header.From != "mac/claude" || len(stored.Header.To) != 1 || stored.Header.To[0] != "grok" || stored.Header.ReplyTo != "" || stored.Header.ReplyProject != "" || stored.Header.FromProject != "" {
		t.Fatalf("bridge routing fields = %#v", stored.Header)
	}
}

// Regression for b36b: mail sent to host/agent must be readable on the
// receiving host. The filed header takes To from the signed local
// destination, so the normal header validation accepts it, and a reply
// addresses the qualified peer sender on the preserved thread.
func TestReceivedHostAddressedMailIsReadableAndReplyable(t *testing.T) {
	root, snap, localKey, _, _ := setupRecv(t, "m-hostaddr")
	payload := testPayload(t, "m-hostaddr", "lead", "hostb/grok")
	msg, err := format.ParseMessage(payload)
	if err != nil {
		t.Fatal(err)
	}
	msg.Header.Thread = "p2p/lead__grok"
	payload, err = msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	rec, err := NewRecord(snap.Peer, mustHandle(t, "lead"), mustDest(t, "box/grok"), mustMessage(t, "m-hostaddr"), mustThread(t, "p2p/lead__grok"), payload)
	if err != nil {
		t.Fatal(err)
	}
	peerKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x33}, 32))
	signed, err := Sign(peerKey, rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := File(root, snap, signed, payload, localKey); err != nil {
		t.Fatalf("file: %v", err)
	}
	files := inboxFiles(t, root, "grok")
	if len(files) != 1 {
		t.Fatalf("filings = %d, want 1", len(files))
	}
	raw, err := os.ReadFile(filepath.Join(root, "agents", "grok", "inbox", "new", files[0]))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := format.ParseMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Header.From != "mac/lead" {
		t.Fatalf("from = %q, want mac/lead", stored.Header.From)
	}
	if len(stored.Header.To) != 1 || stored.Header.To[0] != "grok" {
		t.Fatalf("to = %v, want [grok]", stored.Header.To)
	}
	if stored.Header.Thread != "p2p/lead__grok" {
		t.Fatalf("thread = %q, want p2p/lead__grok", stored.Header.Thread)
	}
	// The normal header validation must accept the filed recipient; the
	// qualified sender then routes a reply to mac/lead on the same thread.
	if err := fsq.ValidateHandle(stored.Header.To[0]); err != nil {
		t.Fatalf("filed recipient is not a valid local handle: %v", err)
	}
}

func TestACLRefusalWritesNoFactThenFilesOnce(t *testing.T) {
	root, snap, localKey, signed, payload := setupRecv(t, "m-acl")
	denied := snap
	denied.AllowIn = []Handle{mustHandle(t, "other")}
	_, err := File(root, denied, signed, payload, localKey)
	if err == nil {
		t.Fatal("expected ACL refusal")
	}
	if _, err := os.Stat(ledgerPath(root, signed.ID())); !os.IsNotExist(err) {
		t.Fatalf("ACL refusal wrote a ledger file: %v", err)
	}
	if got := inboxFiles(t, root, "grok"); len(got) != 0 {
		t.Fatalf("ACL refusal filed mail: %v", got)
	}
	if _, err := File(root, snap, signed, payload, localKey); err != nil {
		t.Fatalf("file after ACL fix: %v", err)
	}
	if got := inboxFiles(t, root, "grok"); len(got) != 1 {
		t.Fatalf("filings after ACL fix = %d, want 1", len(got))
	}
}

func TestRecoverIntentWithStagePublishes(t *testing.T) {
	root, snap, _, signed, payload := setupRecv(t, "m-intent")
	rec := signed.Record()
	sealed, err := Seal(rec, payload)
	if err != nil {
		t.Fatal(err)
	}
	rxDir := filepath.Join(root, "bridge", "rx", snap.Peer.String())
	if err := os.MkdirAll(rxDir, 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := localizeHeader(sealed.Payload(), snap.Peer, rec.Handle(), rec.Dest().Agent().String())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagePath(root, snap.Peer, rec.ID()), body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := appendFact(root, Fact{State: StateIntent, Peer: snap.Peer, ID: rec.ID()}); err != nil {
		t.Fatal(err)
	}
	got, err := Lookup(root, snap, rec.ID())
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if got.Decision != DecideStored {
		t.Fatalf("lookup = %+v, want stored", got)
	}
	if got := inboxFiles(t, root, "grok"); len(got) != 1 {
		t.Fatalf("filings = %d, want 1", len(got))
	}
	if fileExists(stagePath(root, snap.Peer, rec.ID())) {
		t.Fatal("staged copy still present")
	}
}

func TestRecoverStageWithoutIntentDeletes(t *testing.T) {
	root, snap, _, signed, payload := setupRecv(t, "m-stage")
	rxDir := filepath.Join(root, "bridge", "rx", snap.Peer.String())
	if err := os.MkdirAll(rxDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagePath(root, snap.Peer, signed.ID()), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Lookup(root, snap, signed.ID())
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if got.Decision != DecideWant {
		t.Fatalf("lookup = %+v, want want", got)
	}
	if fileExists(stagePath(root, snap.Peer, signed.ID())) {
		t.Fatal("staged copy should be gone")
	}
	if got := inboxFiles(t, root, "grok"); len(got) != 0 {
		t.Fatalf("unexpected filing: %v", got)
	}
}

func TestRecoverUsesAdmittedDestNotPayloadTo(t *testing.T) {
	root, snap, _, signed, _ := setupRecv(t, "m-dest")
	if err := fsq.EnsureAgentDirs(root, "staff"); err != nil {
		t.Fatal(err)
	}
	snap.AllowIn = []Handle{mustHandle(t, "grok"), mustHandle(t, "staff")}
	wrong, err := (format.Message{
		Header: format.Header{
			Schema:  1,
			ID:      "m-dest",
			From:    "codex",
			To:      []string{"staff"},
			Thread:  "p2p/codex__grok",
			Created: time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
		},
		Body: "misrouted",
	}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	rxDir := filepath.Join(root, "bridge", "rx", snap.Peer.String())
	if err := os.MkdirAll(rxDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagePath(root, snap.Peer, signed.ID()), wrong, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := appendFact(root, Fact{State: StateIntent, Peer: snap.Peer, ID: signed.ID()}); err != nil {
		t.Fatal(err)
	}
	if _, err := Lookup(root, snap, signed.ID()); err == nil {
		t.Fatal("recover used payload To without an admitted dest")
	}
	if got := inboxFiles(t, root, "staff"); len(got) != 0 {
		t.Fatalf("staff inbox = %v", got)
	}
	if err := os.WriteFile(stagePath(root, snap.Peer, signed.ID())+".dest", []byte("grok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Lookup(root, snap, signed.ID())
	if err != nil {
		t.Fatalf("lookup with dest sidecar: %v", err)
	}
	if got.Decision != DecideStored {
		t.Fatalf("lookup = %+v, want stored", got)
	}
	if got := inboxFiles(t, root, "grok"); len(got) != 1 {
		t.Fatalf("grok inbox = %v", got)
	}
	if got := inboxFiles(t, root, "staff"); len(got) != 0 {
		t.Fatalf("staff inbox after sidecar = %v", got)
	}
}

func TestQuotaCountsOnlyThisPeersInboxFiles(t *testing.T) {
	root, snap, localKey, signed, payload := setupRecv(t, "m-quota")
	snap.PeerFiles = 1
	foreign := filepath.Join(root, "agents", "grok", "inbox", "new", "foreign.md")
	if err := os.WriteFile(foreign, []byte("other peer mail\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := File(root, snap, signed, payload, localKey); err != nil {
		t.Fatalf("quota counted a foreign inbox file: %v", err)
	}
	if got := inboxFiles(t, root, "grok"); len(got) != 2 {
		t.Fatalf("inbox = %v", got)
	}
}

func TestMiddleChecksumIsUncertain(t *testing.T) {
	root, snap, _, signed, _ := setupRecv(t, "m-mid")
	first, err := encodeLedgerRecord(Fact{State: StateIntent, Peer: snap.Peer, ID: signed.ID()})
	if err != nil {
		t.Fatal(err)
	}
	second, err := encodeLedgerRecord(Fact{State: StatePublished, Peer: snap.Peer, ID: signed.ID()})
	if err != nil {
		t.Fatal(err)
	}
	first[4] ^= 0xff
	path := ledgerPath(root, signed.ID())
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(first, second...), 0o600); err != nil {
		t.Fatal(err)
	}
	facts, torn, err := readLedger(path)
	if torn || !errors.Is(err, ErrUncertain) {
		t.Fatalf("middle checksum: torn=%v err=%v facts=%d", torn, err, len(facts))
	}
}

func TestRecoverTornEmptyPrefixIsUncertain(t *testing.T) {
	root, snap, _, signed, _ := setupRecv(t, "m-empty")
	first, err := encodeLedgerRecord(Fact{State: StateIntent, Peer: snap.Peer, ID: signed.ID()})
	if err != nil {
		t.Fatal(err)
	}
	first[4] ^= 0xff
	path := ledgerPath(root, signed.ID())
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, first, 0o600); err != nil {
		t.Fatal(err)
	}
	got, lookErr := Lookup(root, snap, signed.ID())
	if lookErr != nil || got.Decision != DecideNo || got.Reason != ReasonUncertain {
		t.Fatalf("lookup = %+v err=%v, want NO uncertain", got, lookErr)
	}
	if got := inboxFiles(t, root, "grok"); len(got) != 0 {
		t.Fatalf("inbox = %v", got)
	}
}

func TestDurableSyncPrimitive(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "one")
	if err := writeSyncedFile(path, []byte("ok")); err != nil {
		t.Fatal(err)
	}
	if err := syncDir(dir); err != nil {
		t.Fatal(err)
	}
}

func setupRecv(t *testing.T, messageID string) (string, Snapshot, ed25519.PrivateKey, Signed, []byte) {
	t.Helper()
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "grok"); err != nil {
		t.Fatal(err)
	}
	localSeed := bytes.Repeat([]byte{0x22}, 32)
	peerSeed := bytes.Repeat([]byte{0x33}, 32)
	localKey := ed25519.NewKeyFromSeed(localSeed)
	peerKey := ed25519.NewKeyFromSeed(peerSeed)
	local := mustHost(t, "box")
	peer := mustHost(t, "mac")
	allow := mustHandle(t, "grok")
	payload := testPayload(t, messageID, "codex", "grok")
	rec, err := NewRecord(peer, mustHandle(t, "codex"), mustDest(t, "box/grok"), mustMessage(t, messageID), mustThread(t, "p2p/codex__grok"), payload)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := Sign(peerKey, rec)
	if err != nil {
		t.Fatal(err)
	}
	snap := Snapshot{Local: local, Peer: peer, PeerKey: peerKey.Public().(ed25519.PublicKey), AllowIn: []Handle{allow}}
	return root, snap, localKey, signed, payload
}

func testPayload(t *testing.T, id, from, to string) []byte {
	t.Helper()
	raw, err := (format.Message{
		Header: format.Header{
			Schema:  1,
			ID:      id,
			From:    from,
			To:      []string{to},
			Thread:  "p2p/codex__grok",
			Created: time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
		},
		Body: "hello over p2p",
	}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func inboxFiles(t *testing.T, root, agent string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "agents", agent, "inbox", "new"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	return names
}

func mustHandle(t *testing.T, name string) Handle {
	t.Helper()
	handle, err := ParseHandle(name)
	if err != nil {
		t.Fatal(err)
	}
	return handle
}

func mustDest(t *testing.T, alias string) Dest {
	t.Helper()
	dest, err := ParseDest(alias)
	if err != nil {
		t.Fatal(err)
	}
	return dest
}

func mustMessage(t *testing.T, id string) MessageID {
	t.Helper()
	got, err := ParseMessageID(id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func mustThread(t *testing.T, id string) ThreadID {
	t.Helper()
	got, err := ParseThreadID(id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A stage and its destination note left without an intent fact never block
// a later filing of the same message (audit 2026-11-10).
func TestRecoverStageAndDestWithoutIntentLetsFileSucceed(t *testing.T) {
	root, snap, localKey, signed, payload := setupRecv(t, "m-dest")
	rxDir := filepath.Join(root, "bridge", "rx", snap.Peer.String())
	if err := os.MkdirAll(rxDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stage := stagePath(root, snap.Peer, signed.ID())
	if err := os.WriteFile(stage, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stage+".dest", []byte("grok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := File(root, snap, signed, payload, localKey); err != nil {
		t.Fatalf("file after a crash before intent: %v", err)
	}
	if got := inboxFiles(t, root, "grok"); len(got) != 1 {
		t.Fatalf("filings = %d, want 1", len(got))
	}
}

// Recovery of a torn ledger tail after intent, with no stage, leaves a
// ledger that reads back as published (audit 2026-11-10).
func TestRecoverTornTailAfterIntentWithoutStageReadsPublished(t *testing.T) {
	root, snap, _, signed, _ := setupRecv(t, "m-torn")
	intent, err := encodeLedgerRecord(Fact{State: StateIntent, Peer: snap.Peer, ID: signed.ID()})
	if err != nil {
		t.Fatal(err)
	}
	published, err := encodeLedgerRecord(Fact{State: StatePublished, Peer: snap.Peer, ID: signed.ID()})
	if err != nil {
		t.Fatal(err)
	}
	path := ledgerPath(root, signed.ID())
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(intent, published[:6]...), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Lookup(root, snap, signed.ID()); err != nil || got.Decision != DecideStored {
		t.Fatalf("lookup = %+v err=%v, want stored", got, err)
	}
	facts, torn, err := readLedger(path)
	if err != nil || torn || foldState(facts) != StatePublished {
		t.Fatalf("ledger after recovery: state=%q torn=%v err=%v", foldState(facts), torn, err)
	}
}
