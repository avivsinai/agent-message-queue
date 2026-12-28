package team

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestCloseDeclaredRecordKeepsHistoryAndBlocksLaunch(t *testing.T) {
	root := initializedRoot(t)
	initializeDeclaredSession(t, root, "alpha")
	declaration, err := NewRecord(declaredTestRecord(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureRecord(root, declaration); err != nil {
		t.Fatal(err)
	}
	created, _ := time.Parse(time.RFC3339, declaration.CreatedUTC)
	oldClock := modelHistoryClock
	clock := created.Add(time.Hour)
	modelHistoryClock = func() time.Time { return clock }
	t.Cleanup(func() { modelHistoryClock = oldClock })
	listing, err := ReadAll(root)
	if err != nil || len(listing.Teams) != 1 {
		t.Fatalf("declaration records = %+v, error=%v", listing, err)
	}
	changed := listing.Teams[0]
	changed.Lead.Model = "lead-model-next"
	changed.Coders[0].Model = "coder-model-next"
	if err := EnsureRecord(root, changed); err != nil {
		t.Fatal(err)
	}
	listing, err = ReadAll(root)
	if err != nil || len(listing.Teams) != 1 {
		t.Fatalf("changed declaration = %+v, error=%v", listing, err)
	}
	changed = listing.Teams[0]

	// CI run 52307524780: the session symlink check prints the canonical root.
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	want := "session alpha has a declared team record; close it with " + boardcontract.Quote([]string{"amq", "team", "close", "--root", canonicalRoot, "alpha"}) + " or launch into a new session"
	if err := CheckLaunchAllowed(root, "alpha"); err == nil || err.Error() != want {
		t.Fatalf("open declaration launch refusal = %v, want %q", err, want)
	}
	path := filepath.Join(root, layerDir, "teams", "alpha.json")
	beforeOpenRefusal, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	afterOpenRefusal, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(beforeOpenRefusal, afterOpenRefusal) {
		t.Fatalf("open declaration launch refusal wrote a record: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "alpha", "meta", "launch"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "alpha", "meta", "launch", "binding.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	clock = created.Add(2 * time.Hour)
	closed, err := CloseDeclaredRecord(root, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if closed.State != "closed" || closed.ClosedUTC != clock.UTC().Format(time.RFC3339) || closed.Origin != OriginDeclared {
		t.Fatalf("closed declaration = %+v", closed)
	}
	closedData, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	closedWant := "session alpha has a closed declared team record; launch into a new session"
	if err := CheckLaunchAllowed(root, "alpha"); err == nil || err.Error() != closedWant {
		t.Fatalf("closed declaration launch refusal = %v, want %q", err, closedWant)
	}
	afterClosedRefusal, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(closedData, afterClosedRefusal) {
		t.Fatalf("closed declaration launch refusal wrote a record: %v", err)
	}
	launched := testRecord(root, "alpha")
	launched.Origin = OriginLaunched
	launched.Lead = changed.Lead
	launched.Coders = changed.Coders
	if err := EnsureRecord(root, launched); err == nil {
		t.Fatal("launched record adopted a declaration")
	}
	afterOriginRefusal, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(closedData, afterOriginRefusal) {
		t.Fatalf("origin change modified the declared record: %v", err)
	}
	listing, err = ReadAll(root)
	if err != nil || len(listing.Teams) != 1 {
		t.Fatalf("closed record = %+v, error=%v", listing, err)
	}
	for i, pair := range [][2]Seat{{changed.Lead, listing.Teams[0].Lead}, {changed.Coders[0], listing.Teams[0].Coders[0]}} {
		if pair[0].Model != pair[1].Model || !slices.Equal(pair[0].Models, pair[1].Models) {
			t.Errorf("seat %d model history changed across close: before=%+v after=%+v", i, pair[0].Models, pair[1].Models)
		}
	}
	replayed, err := CloseDeclaredRecord(root, "alpha")
	if err != nil || replayed.ClosedUTC != closed.ClosedUTC {
		t.Fatalf("close replay = %+v, error=%v", replayed, err)
	}
}

func TestCloseDeclaredRecordWithoutSessionFolder(t *testing.T) {
	root := initializedRoot(t)
	initializeDeclaredSession(t, root, "alpha")
	declaration, err := NewRecord(declaredTestRecord(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureRecord(root, declaration); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "alpha"), filepath.Join(root, "alpha-gone")); err != nil {
		t.Fatal(err)
	}
	closed, err := CloseDeclaredRecord(root, "alpha")
	if err != nil || closed.State != "closed" {
		t.Fatalf("close without session folder = %+v, %v", closed, err)
	}
	stored, err := ReadRecord(root, "alpha")
	if err != nil || stored.State != "closed" {
		t.Fatalf("stored close = %+v, %v", stored, err)
	}
	if info, err := os.Stat(filepath.Join(root, launch.DeclaredReservationPath("alpha"))); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("durable name reservation = %+v, %v", info, err)
	}
}

func TestCloseDeclaredRecordRefusesHeldSessionLease(t *testing.T) {
	root := initializedRoot(t)
	initializeDeclaredSession(t, root, "alpha")
	declaration, err := NewRecord(declaredTestRecord(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureRecord(root, declaration); err != nil {
		t.Fatal(err)
	}
	sessionPath := filepath.Join(root, "alpha")
	identity, err := fsq.SnapshotDeliveryRoot(sessionPath)
	if err != nil {
		t.Fatal(err)
	}
	session, err := fsq.OpenDeliveryRoot(sessionPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	lease, err := launch.AcquireDeclarationLease(session, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	if _, err := CloseDeclaredRecord(root, "alpha"); err == nil {
		t.Fatal("close bypassed a held session lease")
	}
	stored, err := ReadRecord(root, "alpha")
	if err != nil || stored.State != "open" {
		t.Fatalf("held-lease close changed the record: %+v, %v", stored, err)
	}
}

func TestCheckLaunchAllowedRefusesBaseReservationWithoutRecord(t *testing.T) {
	root := initializedRoot(t)
	base, err := openQueueRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteDeclaredReservation(base, "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := base.Close(); err != nil {
		t.Fatal(err)
	}
	if err := CheckLaunchAllowed(root, "alpha"); err == nil || !strings.Contains(err.Error(), "declared team name reservation") {
		t.Fatalf("base-only reservation launch refusal = %v", err)
	}
}

func TestDeclareOffersCloseForValidatedBinding(t *testing.T) {
	root := initializedRoot(t)
	initializeDeclaredSession(t, root, "alpha")
	sessionPath := filepath.Join(root, "alpha")
	identity, err := fsq.SnapshotDeliveryRoot(sessionPath)
	if err != nil {
		t.Fatal(err)
	}
	session, err := fsq.OpenDeliveryRoot(sessionPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	nonce := "019c8a2f-2b13-7000-8000-000000000019"
	lease, err := launch.AcquireDeclarationLease(session, nonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	defer func() { _ = session.Close() }()
	declaration, err := NewRecord(declaredTestRecord(root))
	if err != nil {
		t.Fatal(err)
	}
	wantClose := "inside the owning project, run " + boardcontract.Quote([]string{"amq", "launch", "close", "--root", sessionPath}) + " before declaring the team"
	for _, step := range []struct {
		backend   string
		resources []launch.ResourceIdentity
		close     bool
	}{
		{backend: "commands", close: false},
		{backend: "tmux", close: false},
		{backend: "tmux", resources: []launch.ResourceIdentity{{Agent: "director", OpaqueID: "tmux:v1:pane:%1"}}, close: true},
	} {
		binding := launch.BindingRecord{
			Version: launch.BindingVersion, Backend: step.backend, HostIdentity: "host", InstanceIdentity: "instance",
			Profile: "profile", LaunchNonce: nonce, Resources: launch.ResourceIdentitySet{Version: launch.ResourceSetVersion, Resources: step.resources},
		}
		if err := launch.WriteBinding(session, lease, binding); err != nil {
			t.Fatal(err)
		}
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
		err = EnsureRecord(root, declaration)
		if !errors.Is(err, ErrLaunchBindingExists) || strings.Contains(err.Error(), wantClose) != step.close {
			t.Fatalf("%s binding with %d resources: refusal = %v", step.backend, len(step.resources), err)
		}
		if lease, err = launch.AcquireDeclarationLease(session, nonce); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDeclareRefusesUnreadableJournalWithoutBinding(t *testing.T) {
	root := initializedRoot(t)
	initializeDeclaredSession(t, root, "alpha")
	journalPath := filepath.Join(root, "alpha", "meta", "launch", "journal.json")
	if err := os.MkdirAll(filepath.Dir(journalPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journalPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	declaration, err := NewRecord(declaredTestRecord(root))
	if err != nil {
		t.Fatal(err)
	}
	err = EnsureRecord(root, declaration)
	if !errors.Is(err, ErrLaunchBindingExists) || !strings.Contains(err.Error(), "managed launch state exists") || !strings.Contains(err.Error(), "declare the fleet in a new session") || strings.Contains(err.Error(), "cleanup --launch-journal") {
		t.Fatalf("declaration error = %v", err)
	}
	if present, err := RecordEntryExists(root, "alpha"); err != nil || present {
		t.Fatalf("declaration published after unresolved journal: present=%t, %v", present, err)
	}
	after, err := os.ReadFile(journalPath)
	if err != nil || string(after) != "{" {
		t.Fatalf("journal changed after declaration refusal: %q, %v", after, err)
	}
}

func TestDeclareOffersCleanupForReadableInvalidJournal(t *testing.T) {
	root := initializedRoot(t)
	initializeDeclaredSession(t, root, "alpha")
	journalPath := filepath.Join(root, "alpha", "meta", "launch", "journal.json")
	if err := os.MkdirAll(filepath.Dir(journalPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journalPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	declaration, err := NewRecord(declaredTestRecord(root))
	if err != nil {
		t.Fatal(err)
	}
	err = EnsureRecord(root, declaration)
	if !errors.Is(err, ErrLaunchBindingExists) || !strings.Contains(err.Error(), "amq cleanup --launch-journal") || strings.Contains(err.Error(), "new session") {
		t.Fatalf("declaration error = %v", err)
	}
	if present, err := RecordEntryExists(root, "alpha"); err != nil || present {
		t.Fatalf("declaration published after invalid journal: present=%t, %v", present, err)
	}
	after, err := os.ReadFile(journalPath)
	if err != nil || string(after) != "{}" {
		t.Fatalf("journal changed after declaration refusal: %q, %v", after, err)
	}
}

func TestDeclaredCloseRefusesAStaleSnapshot(t *testing.T) {
	root := initializedRoot(t)
	initializeDeclaredSession(t, root, "alpha")
	declaration, err := NewRecord(declaredTestRecord(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureRecord(root, declaration); err != nil {
		t.Fatal(err)
	}
	created, _ := time.Parse(time.RFC3339, declaration.CreatedUTC)
	oldClock := modelHistoryClock
	clock := created.Add(time.Hour)
	modelHistoryClock = func() time.Time { return clock }
	t.Cleanup(func() { modelHistoryClock = oldClock })
	listing, err := ReadAll(root)
	if err != nil {
		t.Fatal(err)
	}
	stale := listing.Teams[0]
	changed := stale
	changed.Lead.Model = "temporary-model"
	if err := EnsureRecord(root, changed); err != nil {
		t.Fatal(err)
	}
	listing, err = ReadAll(root)
	if err != nil {
		t.Fatal(err)
	}
	changed = listing.Teams[0]
	changed.Lead.Model = stale.Lead.Model
	if err := EnsureRecord(root, changed); err != nil {
		t.Fatal(err)
	}
	stale.State = "closed"
	stale.ClosedUTC = clock.UTC().Format(time.RFC3339)
	path := filepath.Join(root, layerDir, "teams", "alpha.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := openBaseRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pinned.Close() }()
	if err := writeRecord(pinned, stale); !errors.Is(err, ErrRecordExists) {
		t.Fatalf("stale close error = %v, want ErrRecordExists", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("stale close replaced newer model history: %v", err)
	}
}

// The removal of its session ends a launched team. Its name stays reserved, so
// neither a launch nor amq team open starts it again.
func TestCloseRemovedRecordEndsLaunchedTeam(t *testing.T) {
	root := initializedRoot(t)
	if err := EnsureRecord(root, testRecord(root, "alpha")); err != nil {
		t.Fatal(err)
	}
	closed, err := CloseRemovedRecord(root, "alpha")
	if err != nil || closed.State != "closed" || closed.ClosedUTC == "" || closed.Origin != OriginLaunched {
		t.Fatalf("removed record = %+v, %v", closed, err)
	}
	if again, err := CloseRemovedRecord(root, "alpha"); err != nil || !recordsEqual(again, closed) {
		t.Fatalf("second close = %+v, %v", again, err)
	}
	if again, err := CloseDeclaredRecord(root, "alpha"); err != nil || !recordsEqual(again, closed) {
		t.Fatalf("team close of an ended team = %+v, %v", again, err)
	}
	want := EndedError("alpha").Error()
	if err := CheckLaunchAllowed(root, "alpha"); err == nil || err.Error() != want {
		t.Fatalf("launch of an ended team = %v, want %q", err, want)
	}
	if _, err := OpenDeclaredRecord(root, "alpha"); err == nil || err.Error() != want {
		t.Fatalf("open of an ended team = %v, want %q", err, want)
	}
}

func TestCloseRefusesLaunchedRecordWithoutWriting(t *testing.T) {
	root := initializedRoot(t)
	if err := EnsureRecord(root, testRecord(root, "alpha")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, layerDir, "teams", "alpha.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CloseDeclaredRecord(root, "alpha"); err == nil || err.Error() != "this team was launched; to end it, run "+boardcontract.Quote([]string{"amq", "session", "remove", "--root", root, "alpha"}) {
		t.Fatalf("launched-record close error = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("launched record changed: %v", err)
	}
	if err := CheckLaunchAllowed(root, "alpha"); err != nil {
		t.Fatalf("managed launch was blocked: %v", err)
	}
	if err := CheckLaunchAllowed(root, "missing"); err != nil {
		t.Fatalf("missing team record blocked launch: %v", err)
	}
}
