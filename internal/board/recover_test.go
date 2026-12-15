package board

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecoverInterruptedPublications(t *testing.T) {
	for _, test := range []struct {
		name    string
		marker  string
		prepare func(t *testing.T, store Store)
	}{
		{name: "journal append", marker: "journal append pending\n", prepare: func(t *testing.T, store Store) {
			if err := os.WriteFile(filepath.Join(store.Dir, journalName), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			journal := filepath.Join(store.Dir, journalName)
			raw, err := os.ReadFile(journal)
			if err != nil {
				t.Fatal(err)
			}
			partial := []byte("{\"generation\":2,\"ops\":[")
			if err := os.WriteFile(journal, append(raw, partial...), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "new base installed", marker: "new base pending: generation 1\n", prepare: func(t *testing.T, store Store) {
			if err := os.WriteFile(filepath.Join(store.Dir, journalName), []byte("stale journal\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "new base not installed", marker: "new base pending: generation 2\n"},
		{name: "durability uncertain", marker: "durability uncertain\n"},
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
			if _, err := store.RecoverPublication(context.Background(), false); err != nil {
				t.Fatalf("dry run: %v", err)
			}
			after, err := os.ReadFile(markerPath)
			if err != nil || string(after) != string(before) {
				t.Fatalf("dry run changed marker: %q, %v", after, err)
			}
			if _, err := store.RecoverPublication(context.Background(), true); err != nil {
				t.Fatalf("recover: %v", err)
			}
			if _, err := store.Read(); err != nil {
				t.Fatalf("recovered store is unreadable: %v", err)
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
