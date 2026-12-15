package team

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func declaredTestRecord(root string) Record {
	record := testRecord(root, "alpha")
	record.Origin = OriginDeclared
	record.SubjectDigest = ""
	record.Lead.Handle = "director"
	record.Lead.Model = "Vendor/Model:Preview"
	record.Coders = []Seat{{
		Handle: "writer", Program: "claude", Model: "Commodity-Model_1", Worktree: record.Repo,
	}}
	return record
}

func initializeDeclaredSession(t *testing.T, root, name string) {
	t.Helper()
	if err := fsq.EnsureRootDirs(filepath.Join(root, name)); err != nil {
		t.Fatal(err)
	}
}

func TestNewRecordSeparatesLaunchedAndDeclaredRecords(t *testing.T) {
	root := t.TempDir()
	canonical := testRecord(root, "alpha")
	canonical.Origin = ""
	launched, err := NewRecord(canonical)
	if err != nil || launched.Origin != OriginLaunched {
		t.Fatalf("default launch declaration: record=%+v, error=%v", launched, err)
	}
	declared, err := NewRecord(declaredTestRecord(root))
	if err != nil || declared.Origin != OriginDeclared || declared.SubjectDigest != "" || declared.Lead.Handle != "director" {
		t.Fatalf("declared existing fleet: record=%+v, error=%v", declared, err)
	}

	unknownOrigin := declaredTestRecord(root)
	unknownOrigin.Origin = "other"
	if _, err := NewRecord(unknownOrigin); err == nil {
		t.Fatal("unknown origin was accepted")
	}
	withSubject := declaredTestRecord(root)
	withSubject.SubjectDigest = canonical.SubjectDigest
	if _, err := NewRecord(withSubject); err == nil {
		t.Fatal("a declared record claimed a launch subject")
	}
	withHistory := declaredTestRecord(root)
	withHistory.Lead.Models = []SeatModel{{Model: withHistory.Lead.Model, Since: withHistory.CreatedUTC}}
	if _, err := NewRecord(withHistory); err == nil {
		t.Fatal("caller model history was accepted by the shared constructor")
	}
}

func TestDeclarationReplayMigratesMissingLaunchFact(t *testing.T) {
	root := initializedRoot(t)
	initializeDeclaredSession(t, root, "alpha")
	declaration, err := NewRecord(declaredTestRecord(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureRecord(root, declaration); err != nil {
		t.Fatal(err)
	}
	stored, err := ReadRecord(root, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	stored.DeclarationFact = ""
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	recordPath := filepath.Join(root, layerDir, "teams", "alpha.json")
	if err := os.WriteFile(recordPath, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	factPath := filepath.Join(root, "alpha", launch.DeclaredFactPath)
	if err := os.Remove(factPath); err != nil {
		t.Fatal(err)
	}
	if err := EnsureRecord(root, stored); err != nil {
		t.Fatal(err)
	}
	migrated, err := ReadRecord(root, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if migrated.DeclarationFact != launch.DeclaredFactPath || migrated.CreatedUTC != stored.CreatedUTC || !slices.Equal(migrated.Lead.Models, stored.Lead.Models) {
		t.Fatalf("migrated declaration = %+v", migrated)
	}
	if _, err := os.Stat(factPath); err != nil {
		t.Fatalf("replayed declaration did not restore the launch fact: %v", err)
	}
	// An identical replay writes no record but restores both launch blockers.
	reservations, err := filepath.Glob(filepath.Join(root, "meta", "launch", "declared-*.json"))
	if err != nil || len(reservations) != 1 {
		t.Fatalf("declared reservations = %v, %v", reservations, err)
	}
	for _, path := range []string{factPath, reservations[0]} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := EnsureRecord(root, migrated); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{factPath, reservations[0]} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("identical replay did not restore %s: %v", path, err)
		}
	}
}

func TestDeclarationRejectsOversizedHistoryBeforePublishing(t *testing.T) {
	root := initializedRoot(t)
	initializeDeclaredSession(t, root, "alpha")
	declaration := declaredTestRecord(root)
	declaration.Coders = make([]Seat, 70)
	for i := range declaration.Coders {
		declaration.Coders[i] = Seat{
			Handle: fmt.Sprintf("writer-%02d", i), Program: "claude",
			Model: strings.Repeat("m", 1000), Worktree: strings.Repeat("/w", 1000),
		}
	}
	declaration, err := NewRecord(declaration)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := json.MarshalIndent(declaration, "", "  ")
	if err != nil || len(initial)+1 >= maxRecordBytes {
		t.Fatalf("initial fixture size = %d, %v", len(initial)+1, err)
	}
	withHistory := declaration
	withHistory.Coders = slices.Clone(declaration.Coders)
	for i, seat := range withHistory.Coders {
		withHistory.Coders[i].Models = []SeatModel{{Model: seat.Model, Since: declaration.CreatedUTC}}
	}
	final, err := json.MarshalIndent(withHistory, "", "  ")
	if err != nil || len(final)+1 <= maxRecordBytes {
		t.Fatalf("final fixture size = %d, %v", len(final)+1, err)
	}
	if err := EnsureRecord(root, declaration); err == nil || !strings.Contains(err.Error(), "team record exceeds 256 KiB") {
		t.Fatalf("oversized declaration error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "alpha", launch.DeclaredFactPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed declaration published its fact: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, launch.DeclaredReservationPath("alpha"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed declaration published its reservation: %v", err)
	}
	if present, err := RecordEntryExists(root, "alpha"); err != nil || present {
		t.Fatalf("failed declaration published a record: present=%t, %v", present, err)
	}
}

func TestFailedDeclarationReservationBlocksLeaseWithoutChildFact(t *testing.T) {
	root := initializedRoot(t)
	initializeDeclaredSession(t, root, "alpha")
	declaration, err := NewRecord(declaredTestRecord(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, layerDir, "manifest.json", "block"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := EnsureRecord(root, declaration); err == nil {
		t.Fatal("declaration with an unwritable manifest succeeded")
	}
	if present, err := RecordEntryExists(root, "alpha"); err != nil || present {
		t.Fatalf("failed declaration published a record: present=%t, %v", present, err)
	}
	if _, err := os.Stat(filepath.Join(root, launch.DeclaredReservationPath("alpha"))); err != nil {
		t.Fatalf("failed declaration lost its base reservation: %v", err)
	}
	factPath := filepath.Join(root, "alpha", launch.DeclaredFactPath)
	if err := os.Remove(factPath); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(filepath.Join(root, "alpha"))
	if err != nil {
		t.Fatal(err)
	}
	session, err := fsq.OpenDeliveryRoot(filepath.Join(root, "alpha"), identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	lease, err := launch.AcquireLease(session, "")
	if err == nil || !strings.Contains(err.Error(), "declared team name reservation") {
		if lease != nil {
			_ = lease.Release()
		}
		t.Fatalf("launch without a child fact bypassed the base reservation: %v", err)
	}
	held, err := launch.AcquireDeclarationLease(session, "")
	if err != nil {
		t.Fatalf("refused launch left its lease record behind: %v", err)
	}
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestFailedReservationWritePublishesNoChildFact(t *testing.T) {
	root := initializedRoot(t)
	initializeDeclaredSession(t, root, "alpha")
	declaration, err := NewRecord(declaredTestRecord(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, launch.DeclaredReservationPath("alpha"), "block"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := EnsureRecord(root, declaration); err == nil {
		t.Fatal("declaration with an unwritable base reservation succeeded")
	}
	if _, err := os.Stat(filepath.Join(root, "alpha", launch.DeclaredFactPath)); !os.IsNotExist(err) {
		t.Fatalf("failed reservation write left a child fact without its base reservation: %v", err)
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
	retry, err := launch.AcquireDeclarationLease(session, "")
	if err != nil {
		t.Fatalf("failed reservation write left the session lease held: %v", err)
	}
	if err := retry.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestTeamOriginIsImmutable(t *testing.T) {
	root := initializedRoot(t)
	launched := testRecord(root, "alpha")
	if err := EnsureRecord(root, launched); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, layerDir, "teams", "alpha.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	redeclared := launched
	redeclared.Origin = OriginDeclared
	redeclared.SubjectDigest = ""
	if err := EnsureRecord(root, redeclared); !errors.Is(err, ErrRecordExists) {
		t.Fatalf("origin change error = %v, want ErrRecordExists", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("origin change modified the launched record: %v", err)
	}
}

func TestDeclaredModelHistoryStartsAtDeclarationTime(t *testing.T) {
	root := initializedRoot(t)
	initializeDeclaredSession(t, root, "alpha")
	declaration, err := NewRecord(declaredTestRecord(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureRecord(root, declaration); err != nil {
		t.Fatal(err)
	}
	listing, err := ReadAll(root)
	if err != nil || len(listing.Teams) != 1 {
		t.Fatalf("records=%+v, error=%v", listing, err)
	}
	record := listing.Teams[0]
	if record.Origin != OriginDeclared || record.SubjectDigest != "" || record.DeclarationFact != launch.DeclaredFactPath {
		t.Fatalf("stored declaration = %+v", record)
	}
	if _, err := os.Stat(filepath.Join(root, "alpha", launch.DeclaredFactPath)); err != nil {
		t.Fatalf("launch-owned declaration fact: %v", err)
	}
	created, _ := time.Parse(time.RFC3339, record.CreatedUTC)
	for i, seat := range record.seats() {
		want := []SeatModel{{Model: seat.Model, Since: record.CreatedUTC}}
		if !slices.Equal(seat.Models, want) {
			t.Errorf("seat %d model history = %+v, want %+v", i, seat.Models, want)
		}
		if model, ok := ModelAt(seat, created.Add(-time.Second)); ok || model != "" {
			t.Errorf("seat %d was attributed before declaration: %q, %v", i, model, ok)
		}
		if model, ok := ModelAt(seat, created); !ok || model != seat.Model || model != want[0].Model {
			t.Errorf("seat %d declaration changed its literal model: %q, %v", i, model, ok)
		}
	}
	redundant := declaration
	redundant.SubjectDigest = ""
	if err := EnsureRecord(root, redundant); err != nil {
		t.Fatalf("identical declaration replay = %v", err)
	}
	changedIdentity := record
	changedIdentity.Repo += "-other"
	if err := EnsureRecord(root, changedIdentity); !errors.Is(err, ErrRecordExists) {
		t.Fatalf("changed declaration error = %v, want ErrRecordExists", err)
	}
}

func TestDeclaredRecordsRejectAmbiguousHandles(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Record)
	}{
		{name: "duplicate handles", change: func(record *Record) { record.Coders[0].Handle = record.Lead.Handle }},
		{name: "human lead", change: func(record *Record) { record.Lead.Handle = "user" }},
		{name: "human coder", change: func(record *Record) { record.Coders[0].Handle = "user" }},
		{name: "invalid declared handle", change: func(record *Record) { record.Coders[0].Handle = "Writer" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			record := declaredTestRecord(t.TempDir())
			test.change(&record)
			if _, err := NewRecord(record); err == nil {
				t.Fatalf("ambiguous declared handles were accepted: %+v", record)
			}
		})
	}
}

func TestDeclarationRefusesALiveLaunchBinding(t *testing.T) {
	root := initializedRoot(t)
	child := filepath.Join(root, "alpha")
	if err := fsq.EnsureRootDirs(child); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(child, "meta", "launch"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(child, "meta", "launch", "binding.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	declaration, err := NewRecord(declaredTestRecord(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureRecord(root, declaration); err == nil {
		t.Fatal("declaration was accepted over a live launch binding")
	}
	if _, err := os.Stat(filepath.Join(root, layerDir, "teams", "alpha.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused declaration wrote a record: %v", err)
	}
}

func TestDeclarationBindingFailuresFailClosed(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*testing.T, string)
	}{
		{name: "session open error", setup: func(t *testing.T, root string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(root, "alpha"), []byte("not a session directory"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "binding read error", setup: func(t *testing.T, root string) {
			t.Helper()
			initializeDeclaredSession(t, root, "alpha")
			if err := os.MkdirAll(filepath.Join(root, "alpha", "meta", "launch", "binding.json"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := initializedRoot(t)
			test.setup(t, root)
			declaration, err := NewRecord(declaredTestRecord(root))
			if err != nil {
				t.Fatal(err)
			}
			if err := EnsureRecord(root, declaration); err == nil {
				t.Fatal("declaration ignored a launch-state read failure")
			}
			if _, err := os.Stat(filepath.Join(root, layerDir, "teams", "alpha.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed declaration wrote a record: %v", err)
			}
		})
	}
}

func TestLegacyRecordReadsDefaultOriginAndPermitsModelChanges(t *testing.T) {
	root := initializedRoot(t)
	legacy := testRecord(root, "alpha")
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, layerDir, "teams")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(path, "alpha.json")
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	listing, err := ReadAll(root)
	if err != nil || len(listing.Teams) != 1 || listing.Teams[0].Origin != OriginLaunched {
		t.Fatalf("legacy read = %+v, error=%v", listing, err)
	}
	afterRead, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(afterRead, append(data, '\n')) {
		t.Fatalf("legacy read rewrote its bytes: %v", err)
	}
	changed := listing.Teams[0]
	changed.Lead.Model = "legacy-next"
	if err := EnsureRecord(root, changed); err != nil {
		t.Fatalf("legacy model change = %v", err)
	}
	listing, err = ReadAll(root)
	if err != nil || len(listing.Teams) != 1 {
		t.Fatalf("changed legacy record = %+v, error=%v", listing, err)
	}
	models := listing.Teams[0].Lead.Models
	if listing.Teams[0].Origin != OriginLaunched || len(models) != 2 || models[1].Model != "legacy-next" {
		t.Fatalf("legacy model history = %+v", listing.Teams[0].Lead)
	}
}
