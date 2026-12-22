package board

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadProjectIDValidatesPublicationHeader(t *testing.T) {
	store, project := acquisitionTestStore(t)
	got, err := store.ReadProjectID(t.Context())
	if err != nil || got != project {
		t.Fatalf("ReadProjectID = %q, %v; want %q", got, err, project)
	}
	path := filepath.Join(store.Dir, "snapshot.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	document["messages"] = "not a message map"
	corruptModel, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, corruptModel, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ReadProjectID(t.Context()); err != nil || got != project {
		t.Fatalf("header-only project read decoded the model: %q, %v", got, err)
	}
	document["generation"] = float64(0)
	corruptHeader, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, corruptHeader, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadProjectID(t.Context()); err == nil {
		t.Fatal("invalid publication header was accepted")
	}
}

// Gate review, 2026-11-29: a generation probe returned the same number for
// a different project's replacement store and validated retained bytes
// instead of refusing ErrProjectChanged.
func TestPublishedGenerationRejectsProjectReplacement(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	initial, err := store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: acquisitionTestInput(t.TempDir(), time.Now())})
	if err != nil {
		t.Fatal(err)
	}
	store.ProjectID = initial.ProjectID
	// Move the current store aside, then install a different store with
	// its own identity and first generation in the same directory.
	moved := store.Dir + ".moved"
	if err := os.Rename(store.Dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PublishedGeneration(context.Background(), nil); !errors.Is(err, ErrProjectChanged) {
		t.Fatalf("project replacement probe = %v, want ErrProjectChanged", err)
	}
}

// Gate review, 2026-11-29: a probe must not treat a different host id as
// the same publication, even when the generation is unchanged.
func TestPublishedGenerationRejectsChangedHost(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	initial, err := store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: acquisitionTestInput(t.TempDir(), time.Now())})
	if err != nil {
		t.Fatal(err)
	}
	store.ProjectID = initial.ProjectID
	path := filepath.Join(store.Dir, "snapshot.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	doc["host_id"] = "another-host"
	replace, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(replace, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PublishedGeneration(context.Background(), nil); err == nil || errors.Is(err, ErrProjectChanged) {
		t.Fatalf("host replacement probe = %v, want invalid board identity", err)
	}
}

// The publication memo advances with the next commit; the serving hot path
// does not retain an obsolete generation.
func TestGenerationMemoAdvancesAfterCommit(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	ctx := context.Background()
	memo := new(GenerationMemo)
	first, err := store.CommitState(ctx, Acquisition{ProjectID: projectID, Input: acquisitionTestInput(t.TempDir(), time.Now())})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.PublishedGeneration(ctx, memo); err != nil || got != first.Generation {
		t.Fatalf("first probe got generation %d, %v, want %d", got, err, first.Generation)
	}
	second, err := store.CommitState(ctx, Acquisition{ProjectID: projectID, Input: acquisitionTestInput(t.TempDir(), time.Now().Add(5*time.Minute))})
	if err != nil {
		t.Fatal(err)
	}
	if second.Generation <= first.Generation {
		t.Fatalf("test commits did not advance: %d then %d", first.Generation, second.Generation)
	}
	if got, err := store.PublishedGeneration(ctx, memo); err != nil || got != second.Generation {
		t.Fatalf("memo after commit got generation %d, %v, want %d", got, err, second.Generation)
	}
}
