package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func writeRecoveryJournal(contents string) func(*testing.T, Store) {
	return func(t *testing.T, store Store) {
		if err := os.WriteFile(filepath.Join(store.Dir, journalName), []byte(contents), 0o600); err != nil {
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
		{name: "new base installed", marker: "new base pending: generation 1\n", wantAction: RecoveryJournalRemove, prepare: writeRecoveryJournal("{\"generation\":1,\"ops\":[{\"p\":[\"generation\"],\"v\":1},{\"p\":[\"facts\"],\"v\":{}}]}\n")},
		{name: "new base installed discards older journal", marker: "new base pending: generation 3\n", wantAction: RecoveryJournalRemove, prepare: func(t *testing.T, store Store) {
			rewriteRecoverySnapshot(t, store, func(snapshot map[string]any) { snapshot["generation"] = 3 })
			writeRecoveryJournal("{\"generation\":2,\"ops\":[{\"p\":[\"generation\"],\"v\":2},{\"p\":[\"facts\"],\"v\":{}}]}\n")(t, store)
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
