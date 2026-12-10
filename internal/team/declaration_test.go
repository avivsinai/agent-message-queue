package team

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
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
	if record.Origin != OriginDeclared || record.SubjectDigest != "" {
		t.Fatalf("stored declaration = %+v", record)
	}
	created, _ := time.Parse(time.RFC3339, record.CreatedUTC)
	for i, seat := range append([]Seat{record.Lead}, record.Coders...) {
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
