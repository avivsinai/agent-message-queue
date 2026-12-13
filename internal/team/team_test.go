package team

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func testRecord(root, name string) Record {
	repo := filepath.Join(filepath.Dir(root), "repo")
	return Record{
		Schema: SchemaVersion, Name: name, Repo: repo, Session: name, State: "open",
		SubjectDigest: "sha256:" + strings.Repeat(hashChar(name), 64),
		Lead:          Seat{Handle: name + "-lead", Program: "claude", Model: "claude-example", Worktree: repo},
		Coders:        []Seat{}, CreatedUTC: "2026-12-09T20:00:00Z",
	}
}

func hashChar(name string) string {
	if name == "alpha" {
		return "a"
	}
	return "b"
}

func initializedRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), ".agent-mail")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestEnsureRecordRoundTripsAndPreservesDifferentRecord(t *testing.T) {
	root := initializedRoot(t)
	record := testRecord(root, "alpha")
	if err := EnsureRecord(root, record); err != nil {
		t.Fatal(err)
	}
	if err := EnsureRecord(root, record); err != nil {
		t.Fatalf("identical record did not replay: %v", err)
	}
	records, err := List(root)
	if err != nil || len(records) != 1 || records[0].Coders == nil || len(records[0].Coders) != 0 {
		t.Fatalf("records = %#v, %v", records, err)
	}
	if records[0].SubjectDigest != record.SubjectDigest {
		t.Fatalf("record lost its launch subject: %#v", records[0])
	}
	path := filepath.Join(root, layerDir, "teams", "alpha.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	record.CreatedUTC = "2026-12-09T20:00:01Z"
	if err := EnsureRecord(root, record); !errors.Is(err, ErrRecordExists) {
		t.Fatalf("different record error = %v, want ErrRecordExists", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("different record was modified: %v", err)
	}
	if bytes.Contains(after, []byte("body")) {
		t.Fatal("record contains message text")
	}
}

func TestRecordEntryExistsIncludesCorruptAndNonRegularEntries(t *testing.T) {
	root := initializedRoot(t)
	if present, err := RecordEntryExists(root, "alpha"); err != nil || present {
		t.Fatalf("absent record = %t, %v", present, err)
	}
	if err := EnsureRecord(root, testRecord(root, "alpha")); err != nil {
		t.Fatal(err)
	}
	if present, err := RecordEntryExists(root, "alpha"); err != nil || !present {
		t.Fatalf("regular record = %t, %v", present, err)
	}
	dir := filepath.Join(root, layerDir, "teams")
	if err := os.WriteFile(filepath.Join(dir, "corrupt.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "directory.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"corrupt", "directory"} {
		if present, err := RecordEntryExists(root, name); err != nil || !present {
			t.Errorf("%s entry = %t, %v", name, present, err)
		}
	}
}

func TestEnsureRecordConcurrentDifferentWritersPreserveOne(t *testing.T) {
	root := initializedRoot(t)
	first, second := testRecord(root, "alpha"), testRecord(root, "alpha")
	second.CreatedUTC = "2026-12-09T20:00:01Z"
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, record := range []Record{first, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- EnsureRecord(root, record)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	succeeded, refused := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrRecordExists):
			refused++
		default:
			t.Fatalf("unexpected concurrent write error: %v", err)
		}
	}
	if succeeded != 1 || refused != 1 {
		t.Fatalf("successes = %d, refusals = %d; want 1 each", succeeded, refused)
	}
	records, err := List(root)
	if err != nil || len(records) != 1 || (records[0].CreatedUTC != first.CreatedUTC && records[0].CreatedUTC != second.CreatedUTC) {
		t.Fatalf("records = %#v, %v", records, err)
	}
}

func TestReadAllSortsRecordsAndSkipsConsumedTrailingJSON(t *testing.T) {
	root := initializedRoot(t)
	record := testRecord(root, "alpha")
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, layerDir, "teams")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "alpha.json"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "bad.json"), append(data, []byte(" {}")...), 0o600); err != nil {
		t.Fatal(err)
	}
	listing, err := ReadAll(root)
	if err != nil || len(listing.Teams) != 1 {
		t.Fatalf("records = %#v, %v", listing.Teams, err)
	}
	if len(listing.Skipped) != 1 || listing.Skipped[0].Name != "bad.json" || !strings.Contains(listing.Skipped[0].Reason, "trailing JSON") {
		t.Fatalf("skipped = %#v", listing.Skipped)
	}
}

func TestEnsureRecordRejectsUncommittedOrConflictBeforeWriting(t *testing.T) {
	root := initializedRoot(t)
	for _, record := range []Record{
		func() Record { r := testRecord(root, "alpha"); r.State = "closed"; return r }(),
		func() Record { r := testRecord(root, strings.Repeat("a", maxNameBytes+1)); return r }(),
		func() Record { r := testRecord(root, "agents"); return r }(),
	} {
		if err := EnsureRecord(root, record); err == nil {
			t.Fatalf("EnsureRecord(%q) accepted invalid record", record.Name)
		}
	}
	if _, err := os.Stat(filepath.Join(root, layerDir, "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("invalid team created extension metadata: %v", err)
	}
}
