package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func writeRecoveryJournal(contents string) func(*testing.T, Store) {
	return func(t *testing.T, store Store) {
		// Replace atomically: os.WriteFile would truncate in place and, when
		// keepBackup hard-linked the journal, silently rewrite the backup too.
		if _, err := store.writeFile(journalName, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func rewriteRecoverySnapshot(t *testing.T, store Store, change func(map[string]any)) {
	t.Helper()
	path := filepath.Join(store.Dir, "snapshot.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot map[string]any
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	change(snapshot)
	raw, err = json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// prepareRecoveryCompaction publishes a journal-backed generation, then runs
// the real compaction steps through installation of the new base. The marker
// and old journal remain for recovery.
func prepareRecoveryCompaction(t *testing.T, store Store, generation uint64) {
	t.Helper()
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	previous, err := store.readPendingPublication()
	if err != nil {
		t.Fatal(err)
	}
	for state.Generation < generation-1 {
		state.Usage = &UsageView{HeldSince: time.Unix(int64(state.Generation), 0).UTC()}
		state.Generation++
		data, err := snapshotBytes(&state)
		if err != nil {
			t.Fatal(err)
		}
		ops, err := diffRaw(previous.base, data, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		record, err := json.Marshal(journalRecord{Generation: state.Generation, Ops: ops})
		if err != nil {
			t.Fatal(err)
		}
		record = append(record, '\n')
		section := io.NewSectionReader(bytes.NewReader(record), 0, int64(len(record)))
		if err := store.appendJournal(section); err != nil {
			t.Fatal(err)
		}
		previous = rawPublication{base: previous.base, journal: append(previous.journal, record...)}
	}
	if err := store.keepBackup(); err != nil {
		t.Fatal(err)
	}
	state.Usage = &UsageView{HeldSince: time.Unix(int64(state.Generation), 0).UTC()}
	state.Generation++
	data, err := snapshotBytes(&state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.writeFile("snapshot.json", append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverInterruptedPublications(t *testing.T) {
	for _, test := range []struct {
		name           string
		marker         string
		prepare        func(t *testing.T, store Store)
		wantAction     string
		wantGeneration uint64
	}{
		{name: "journal append before file exists", marker: "journal append pending\n", wantAction: RecoveryJournalKeep},
		{name: "journal append after truncate", marker: "journal append pending\n", wantAction: RecoveryJournalKeep, prepare: writeRecoveryJournal("")},
		{name: "journal append complete record", marker: "journal append pending\n", wantAction: RecoveryJournalKeep, prepare: writeRecoveryJournal("{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"facts\"],\"v\":{}}]}\n"), wantGeneration: 2},
		{name: "journal append partial tail", marker: "journal append pending\n", wantAction: RecoveryJournalRemove, prepare: writeRecoveryJournal("{\"generation\":2,\"ops\":[")},
		{name: "journal append keeps complete records", marker: "journal append pending\n", wantAction: RecoveryJournalTruncate, prepare: writeRecoveryJournal("{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"facts\"],\"v\":{}}]}\n{\"generation\":3,\"ops\":["), wantGeneration: 2},
		{name: "new base installed", marker: "new base pending: generation 2\n", wantAction: RecoveryJournalRemove, prepare: func(t *testing.T, store Store) {
			prepareRecoveryCompaction(t, store, 2)
		}, wantGeneration: 2},
		{name: "new base installed discards older journal", marker: "new base pending: generation 3\n", wantAction: RecoveryJournalRemove, prepare: func(t *testing.T, store Store) {
			prepareRecoveryCompaction(t, store, 3)
		}, wantGeneration: 3},
		{name: "new base not installed", marker: "new base pending: generation 2\n", wantAction: RecoveryJournalKeep},
		{name: "durability uncertain", marker: "durability uncertain\n", wantAction: RecoveryJournalKeep},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, _ := acquisitionTestStore(t)
			if test.prepare != nil {
				test.prepare(t, store)
			}
			markerPath := filepath.Join(store.Dir, "write-pending")
			if err := os.WriteFile(markerPath, []byte(test.marker), 0o600); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(markerPath)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := store.RecoverPublication(context.Background(), false)
			if err != nil {
				t.Fatalf("dry run: %v", err)
			}
			if plan.JournalAction != test.wantAction {
				t.Fatalf("journal action = %q, want %q", plan.JournalAction, test.wantAction)
			}
			after, err := os.ReadFile(markerPath)
			if err != nil || string(after) != string(before) {
				t.Fatalf("dry run changed marker: %q, %v", after, err)
			}
			if _, err := store.RecoverPublication(context.Background(), true); err != nil {
				t.Fatalf("recover: %v", err)
			}
			snapshot, err := store.Read()
			if err != nil {
				t.Fatalf("recovered store is unreadable: %v", err)
			}
			wantGeneration := test.wantGeneration
			if wantGeneration == 0 {
				wantGeneration = 1
			}
			if snapshot.Generation != wantGeneration {
				t.Fatalf("recovered generation = %d, want %d", snapshot.Generation, wantGeneration)
			}
			if test.wantAction == RecoveryJournalRemove {
				if _, err := os.Lstat(filepath.Join(store.Dir, journalName)); !os.IsNotExist(err) {
					t.Fatalf("journal remains after removal: %v", err)
				}
			}
		})
	}
}

// Regression for the zf79 review: replay collapses records before the
// snapshot is validated, so a foreign intermediate generation whose project
// ID gen 3 restores would pass a final-state check and expose foreign facts.
func TestRecoverRefusesForeignGenerationRestoredLater(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	writeRecoveryJournal("{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"facts\"],\"v\":{}},{\"p\":[\"project_id\"],\"v\":\"project-other\"},{\"p\":[\"facts_digest\"],\"v\":\"foreign\"}]}\n{\"generation\":3,\"ops\":[{\"p\":[\"generation\"],\"v\":3},{\"p\":[\"project_id\"],\"v\":\""+projectID+"\"}]}\n")(t, store)
	marker := []byte("journal append pending\n")
	markerPath := filepath.Join(store.Dir, "write-pending")
	if err := os.WriteFile(markerPath, marker, 0o600); err != nil {
		t.Fatal(err)
	}
	journalBefore, err := os.ReadFile(filepath.Join(store.Dir, journalName))
	if err != nil {
		t.Fatal(err)
	}
	snapshotBefore, err := os.ReadFile(filepath.Join(store.Dir, "snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.RecoverPublication(context.Background(), true)
	var refusal *RecoveryRefusal
	if !errors.As(err, &refusal) || refusal.Reason != "publication_identity" {
		t.Fatalf("refusal = %v, want publication_identity", err)
	}
	markerAfter, markerErr := os.ReadFile(markerPath)
	journalAfter, journalErr := os.ReadFile(filepath.Join(store.Dir, journalName))
	snapshotAfter, snapshotErr := os.ReadFile(filepath.Join(store.Dir, "snapshot.json"))
	if markerErr != nil || journalErr != nil || snapshotErr != nil || !bytes.Equal(markerAfter, marker) || !bytes.Equal(journalAfter, journalBefore) || !bytes.Equal(snapshotAfter, snapshotBefore) {
		t.Fatal("refusal changed the retained publication")
	}
}

// Regression for the zf79 review: the predecessor replay must enforce the
// same per-record project pin, and a refusal must not touch the backup pair.
func TestRecoverRefusesForeignGenerationInPredecessor(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	prepareRecoveryCompaction(t, store, 4)
	journal := "{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"facts\"],\"v\":{}},{\"p\":[\"project_id\"],\"v\":\"project-other\"},{\"p\":[\"facts_digest\"],\"v\":\"foreign\"}]}\n{\"generation\":3,\"ops\":[{\"p\":[\"generation\"],\"v\":3},{\"p\":[\"project_id\"],\"v\":\"" + projectID + "\"}]}\n"
	writeRecoveryJournal(journal)(t, store)
	if err := os.WriteFile(filepath.Join(store.Dir, backupJournalName), []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := []byte("new base pending: generation 4\n")
	markerPath := filepath.Join(store.Dir, "write-pending")
	if err := os.WriteFile(markerPath, marker, 0o600); err != nil {
		t.Fatal(err)
	}
	readAll := func() map[string][]byte {
		files := map[string][]byte{}
		for _, name := range []string{"write-pending", journalName, "snapshot.json", "snapshot.backup.json", backupJournalName} {
			raw, err := os.ReadFile(filepath.Join(store.Dir, name))
			if err != nil {
				t.Fatal(err)
			}
			files[name] = raw
		}
		return files
	}
	before := readAll()
	_, err := store.RecoverPublication(context.Background(), true)
	var refusal *RecoveryRefusal
	if !errors.As(err, &refusal) || refusal.Reason != "publication_identity" {
		t.Fatalf("refusal = %v, want publication_identity", err)
	}
	after := readAll()
	for name, raw := range before {
		if !bytes.Equal(after[name], raw) {
			t.Fatalf("refusal changed %s", name)
		}
	}
}

func TestInterruptedPublicationNamesRecoveryCommand(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	if err := os.WriteFile(filepath.Join(store.Dir, "write-pending"), []byte("pending\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Read(); err == nil || !strings.Contains(err.Error(), "run amq-board recover") {
		t.Fatalf("interrupted publication error = %v", err)
	}
	if _, err := store.PublishedGeneration(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "run amq-board recover") {
		t.Fatalf("interrupted generation error = %v", err)
	}
}

func TestRecoveryRefusalsKeepTheInterruptedPublicationUnchanged(t *testing.T) {
	for _, test := range []struct {
		name     string
		marker   string
		journal  string
		snapshot func(map[string]any)
		reason   string
	}{
		{name: "extra marker line", marker: "new base pending: generation 1\nextra\n", journal: "stale\n", reason: "unknown_marker"},
		{name: "noncanonical generation", marker: "new base pending: generation 01\n", journal: "stale\n", reason: "unknown_marker"},
		{name: "invalid retained journal", marker: "durability uncertain\n", journal: "not json\n", reason: "retained_publication_invalid"},
		{name: "new base does not discard an invalid retained journal", marker: "new base pending: generation 1\n", journal: "stale journal\n", reason: "retained_publication_invalid"},
		{name: "new base does not discard a newer journal", marker: "new base pending: generation 1\n", journal: "{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"facts\"],\"v\":{}}]}\n", reason: "retained_publication_invalid"},
		{name: "durability uncertain validates snapshot schema", marker: "durability uncertain\n", snapshot: func(snapshot map[string]any) { snapshot["schema"] = "invalid" }, reason: "retained_publication_invalid"},
		{name: "journal does not continue snapshot", marker: "journal append pending\n", journal: "{\"generation\":3,\"ops\":[]}\n", reason: "retained_publication_invalid"},
		{name: "new base absent with unrelated retained pair", marker: "new base pending: generation 2\n", journal: "{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"facts\"],\"v\":{}}]}\n", reason: "retained_publication_invalid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, _ := acquisitionTestStore(t)
			writeRecoveryJournal(test.journal)(t, store)
			if test.snapshot != nil {
				rewriteRecoverySnapshot(t, store, test.snapshot)
			}
			marker := []byte(test.marker)
			markerPath := filepath.Join(store.Dir, "write-pending")
			if err := os.WriteFile(markerPath, marker, 0o600); err != nil {
				t.Fatal(err)
			}
			journalBefore, err := os.ReadFile(filepath.Join(store.Dir, journalName))
			if err != nil {
				t.Fatal(err)
			}
			snapshotBefore, err := os.ReadFile(filepath.Join(store.Dir, "snapshot.json"))
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.RecoverPublication(context.Background(), true)
			var refusal *RecoveryRefusal
			if !errors.As(err, &refusal) || refusal.Reason != test.reason {
				t.Fatalf("refusal = %v, want reason %q", err, test.reason)
			}
			markerAfter, markerErr := os.ReadFile(markerPath)
			journalAfter, journalErr := os.ReadFile(filepath.Join(store.Dir, journalName))
			snapshotAfter, snapshotErr := os.ReadFile(filepath.Join(store.Dir, "snapshot.json"))
			if markerErr != nil || journalErr != nil || snapshotErr != nil || !bytes.Equal(markerAfter, marker) || !bytes.Equal(journalAfter, journalBefore) || !bytes.Equal(snapshotAfter, snapshotBefore) {
				t.Fatalf("refusal changed files: marker %q (%v), journal %q (%v), snapshot %q (%v)", markerAfter, markerErr, journalAfter, journalErr, snapshotAfter, snapshotErr)
			}
		})
	}
}

func TestRecoverRefusesUnprovenObsoleteJournals(t *testing.T) {
	for _, test := range []struct {
		name            string
		journal         string
		matchingBackup  bool
		maskBackupField string
		maskBackupValue any
		wantReason      string
	}{
		{name: "invalid operation", journal: "{\"generation\":2,\"ops\":[{\"p\":[],\"v\":{}}]}\n", matchingBackup: true},
		{name: "unrelated valid chain", journal: "{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"facts\"],\"v\":{}}]}\n"},
		// Regression for the #2552 review: a foreign backup base whose host_id
		// a journal op restores must still fail the base identity check.
		{name: "journal masks foreign backup host", journal: "{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"facts\"],\"v\":{}},{\"p\":[\"host_id\"],\"v\":\"host-test\"}]}\n", matchingBackup: true, maskBackupField: "host_id", maskBackupValue: "foreign-host", wantReason: "publication_identity"},
		// Regression for zf79: a same-root same-host backup from another
		// project must refuse even though the replay is otherwise valid.
		{name: "predecessor backup from another project", journal: "{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"facts\"],\"v\":{}}]}\n", matchingBackup: true, maskBackupField: "project_id", maskBackupValue: "project-other", wantReason: "publication_identity"},
		// Regression for zf79: a journal that changes the project ID out from
		// under a valid primary base must refuse on the replayed state.
		{name: "replayed project ID change", journal: "{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"facts\"],\"v\":{}},{\"p\":[\"project_id\"],\"v\":\"project-other\"}]}\n", matchingBackup: true, wantReason: "publication_identity"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, _ := acquisitionTestStore(t)
			prepareRecoveryCompaction(t, store, 3)
			writeRecoveryJournal(test.journal)(t, store)
			if test.maskBackupField != "" {
				// The retained journal still matches the backup byte for byte;
				// the replayed state looks local when a gen 2 op sets the field
				// back, so only the base header check catches the foreign base.
				// Rewrite the backup directly: keepBackup's rename is a no-op
				// when the backup already links the same base.
				path := filepath.Join(store.Dir, "snapshot.backup.json")
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var snapshot map[string]any
				if err := json.Unmarshal(raw, &snapshot); err != nil {
					t.Fatal(err)
				}
				snapshot[test.maskBackupField] = test.maskBackupValue
				raw, err = json.Marshal(snapshot)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := store.writeFile("snapshot.backup.json", raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if test.matchingBackup {
				// keepBackup preserves these same bytes: the new proof must reach
				// replay and reject the invalid operation, not stop at provenance.
				if err := os.WriteFile(filepath.Join(store.Dir, backupJournalName), []byte(test.journal), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			marker := []byte("new base pending: generation 3\n")
			markerPath := filepath.Join(store.Dir, "write-pending")
			if err := os.WriteFile(markerPath, marker, 0o600); err != nil {
				t.Fatal(err)
			}
			journalBefore, err := os.ReadFile(filepath.Join(store.Dir, journalName))
			if err != nil {
				t.Fatal(err)
			}
			snapshotBefore, err := os.ReadFile(filepath.Join(store.Dir, "snapshot.json"))
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.RecoverPublication(context.Background(), true)
			wantReason := test.wantReason
			if wantReason == "" {
				wantReason = "retained_publication_invalid"
			}
			var refusal *RecoveryRefusal
			if !errors.As(err, &refusal) || refusal.Reason != wantReason {
				t.Fatalf("refusal = %v, want %s", err, wantReason)
			}
			markerAfter, markerErr := os.ReadFile(markerPath)
			journalAfter, journalErr := os.ReadFile(filepath.Join(store.Dir, journalName))
			snapshotAfter, snapshotErr := os.ReadFile(filepath.Join(store.Dir, "snapshot.json"))
			if markerErr != nil || journalErr != nil || snapshotErr != nil || !bytes.Equal(markerAfter, marker) || !bytes.Equal(journalAfter, journalBefore) || !bytes.Equal(snapshotAfter, snapshotBefore) {
				t.Fatalf("refusal changed files: marker %q (%v), journal %q (%v), snapshot %q (%v)", markerAfter, markerErr, journalAfter, journalErr, snapshotAfter, snapshotErr)
			}
		})
	}
}

func TestRecoverRefusesUnsafeDirectoryAndChangedIdentity(t *testing.T) {
	t.Run("unsafe directory", func(t *testing.T) {
		store, _ := acquisitionTestStore(t)
		markerPath := filepath.Join(store.Dir, "write-pending")
		marker := []byte("journal append pending\n")
		if err := os.WriteFile(markerPath, marker, 0o600); err != nil {
			t.Fatal(err)
		}
		journalPath := filepath.Join(store.Dir, "writer.lock")
		if err := os.Remove(journalPath); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(store.Dir, "snapshot.json"), journalPath); err != nil {
			t.Fatal(err)
		}
		_, err := store.RecoverPublication(context.Background(), true)
		var refusal *RecoveryRefusal
		if !errors.As(err, &refusal) || refusal.Reason != "unsafe_directory" {
			t.Fatalf("refusal = %v, want unsafe_directory", err)
		}
		got, readErr := os.ReadFile(markerPath)
		if readErr != nil || !bytes.Equal(got, marker) {
			t.Fatalf("refusal changed marker: %q, %v", got, readErr)
		}
	})
	t.Run("live identity changed", func(t *testing.T) {
		store, _ := acquisitionTestStore(t)
		markerPath := filepath.Join(store.Dir, "write-pending")
		marker := []byte("journal append pending\n")
		if err := os.WriteFile(markerPath, marker, 0o600); err != nil {
			t.Fatal(err)
		}
		store.BaseRootID = "changed-identity"
		_, err := store.RecoverPublication(context.Background(), true)
		var refusal *RecoveryRefusal
		if !errors.As(err, &refusal) || refusal.Reason != "identity_mismatch" {
			t.Fatalf("refusal = %v, want identity_mismatch", err)
		}
		got, readErr := os.ReadFile(markerPath)
		if readErr != nil || !bytes.Equal(got, marker) {
			t.Fatalf("refusal changed marker: %q, %v", got, readErr)
		}
	})
}

func TestRecoverFinalSyncFailureRestoresDurabilityMarker(t *testing.T) {
	for _, test := range []struct {
		name       string
		marker     string
		prepare    func(*testing.T, Store)
		wantMarker string
	}{
		{name: "before marker removal", marker: "new base pending: generation 1\n", wantMarker: "new base pending: generation 1\n"},
		{name: "after marker removal", marker: "journal append pending\n", prepare: writeRecoveryJournal("{\"generation\":2,\"ops\":["), wantMarker: "durability uncertain\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, _ := acquisitionTestStore(t)
			if test.prepare != nil {
				test.prepare(t, store)
			}
			markerPath := filepath.Join(store.Dir, "write-pending")
			if err := os.WriteFile(markerPath, []byte(test.marker), 0o600); err != nil {
				t.Fatal(err)
			}
			failure := errors.New("sync failed")
			calls := 0
			failed := false
			storeSyncs := 0
			restore := fsq.SetPackageSyncDirFaultForTest(func(dir string) error {
				calls++
				if failed || dir != store.Dir {
					return nil
				}
				storeSyncs++
				if test.prepare != nil && storeSyncs == 1 {
					return nil
				}
				failed = true
				return failure
			})
			defer restore()
			_, err := store.RecoverPublication(context.Background(), true)
			if !errors.Is(err, failure) || calls == 0 {
				t.Fatalf("recovery error = %v after %d sync calls", err, calls)
			}
			marker, readErr := os.ReadFile(markerPath)
			if readErr != nil || string(marker) != test.wantMarker {
				t.Fatalf("recovery error = %v; restored marker = %q, %v; want %q", err, marker, readErr, test.wantMarker)
			}
		})
	}
}

func TestRecoverKeepSyncsRetainedFilesBeforeMarkerRemoval(t *testing.T) {
	for _, test := range []struct {
		name     string
		failCall int
	}{
		{name: "snapshot sync", failCall: 1},
		{name: "journal sync", failCall: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, _ := acquisitionTestStore(t)
			writeRecoveryJournal("{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"facts\"],\"v\":{}}]}\n")(t, store)
			markerPath := filepath.Join(store.Dir, "write-pending")
			marker := []byte("durability uncertain\n")
			if err := os.WriteFile(markerPath, marker, 0o600); err != nil {
				t.Fatal(err)
			}
			failure := errors.New("file sync failed")
			calls := 0
			fsq.SetPackageFileSyncFaultForTest(func() error {
				calls++
				if calls == test.failCall {
					return failure
				}
				return nil
			})
			t.Cleanup(func() { fsq.SetPackageFileSyncFaultForTest(nil) })
			_, err := store.RecoverPublication(context.Background(), true)
			if !errors.Is(err, failure) {
				t.Fatalf("recovery error = %v after %d sync calls, want injected failure", err, calls)
			}
			got, readErr := os.ReadFile(markerPath)
			if readErr != nil || !bytes.Equal(got, marker) {
				t.Fatalf("file sync failure changed marker: %q, %v", got, readErr)
			}
		})
	}
}

func TestRecoverKeepSyncsBeforeMarkerRemoval(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	markerPath := filepath.Join(store.Dir, "write-pending")
	if err := os.WriteFile(markerPath, []byte("durability uncertain\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("sync failed")
	restore := fsq.SetPackageSyncDirFaultForTest(func(dir string) error {
		if dir == store.Dir {
			return failure
		}
		return nil
	})
	defer restore()
	_, err := store.RecoverPublication(context.Background(), true)
	if !errors.Is(err, failure) {
		t.Fatalf("recovery error = %v, want sync failure", err)
	}
	marker, readErr := os.ReadFile(markerPath)
	if readErr != nil || string(marker) != "durability uncertain\n" {
		t.Fatalf("sync failure changed marker: %q, %v", marker, readErr)
	}
}

func TestRecoverUnknownMarkerRefusesUnchanged(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	marker := []byte("operator intervention required\n")
	path := filepath.Join(store.Dir, "write-pending")
	if err := os.WriteFile(path, marker, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecoverPublication(context.Background(), true); err == nil {
		t.Fatal("unknown marker recovered")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != string(marker) {
		t.Fatalf("refusal changed marker: %q, %v", raw, err)
	}
}
