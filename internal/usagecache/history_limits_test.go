package usagecache

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func TestHistoryWriteLimitPreservesReadableIndex(t *testing.T) {
	store, err := newHistoryStore(filepath.Join(t.TempDir(), "history"))
	if err != nil {
		t.Fatal(err)
	}
	path := "/work/one.jsonl"
	file := HistoryFile{Harness: "pi", Cwd: "/work/demo", Fingerprint: "test", Cursor: HistoryCursor{Size: 1, Offset: 1}}
	if err := store.SaveIndex(HistoryIndex{Revision: 7, Files: map[string]HistoryFile{path: file}}); err != nil {
		t.Fatal(err)
	}
	large := file
	large.Cwd = strings.Repeat("x", maxHistoryIndex)
	err = store.SaveIndex(HistoryIndex{Revision: 8, Files: map[string]HistoryFile{path: large}})
	if !errors.Is(err, edge.ErrHistoryLimit) {
		t.Fatalf("oversized index write = %v", err)
	}
	index, err := store.LoadIndex()
	if err != nil || index.Revision != 7 || index.Files[path].Cwd != file.Cwd {
		t.Fatalf("last readable index was replaced: revision=%d cwd=%q err=%v", index.Revision, index.Files[path].Cwd, err)
	}
}

func TestModelCostHistoryMaximumSizeRoundTrip(t *testing.T) {
	store, err := newHistoryStore(filepath.Join(t.TempDir(), "history"))
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte{' '}, maxHistoryIndex-1)
	data[0], data[len(data)-1] = '[', ']'
	if err := store.SaveModelCostHistory("project", data); err != nil {
		t.Fatal(err)
	}
	if _, found := store.LoadModelCostHistory("project"); !found {
		t.Fatal("a maximum-size publication cannot be loaded")
	}
	data = append(data, ' ')
	if err := store.SaveModelCostHistory("project", data); !errors.Is(err, edge.ErrHistoryLimit) {
		t.Fatalf("JSON whose newline exceeds the byte ceiling: %v", err)
	}
}

// Field defect: two projects wrote one file, so each pass of one project
// removed the answer of the other.
// A report found no answer for project 0, the oldest writer. It keeps its next
// answer, and the bound removes the oldest project that no report asked for.
func TestModelCostHistoryKeepsTheAnswerThatAReportAskedFor(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "history")
	store, err := newHistoryStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AskModelCostHistory("0"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a report made the history directory: %v", err)
	}
	if err := store.ensureDir(); err != nil {
		t.Fatal(err)
	}
	if err := store.AskModelCostHistory("0"); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	for i := range maxModelCostProjects + 1 {
		project := strconv.Itoa(i)
		if err := store.SaveModelCostHistory(project, []byte(project)); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(dir, modelCostHistoryFile(project)), old, old.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range maxModelCostProjects + 1 {
		if _, found := store.LoadModelCostHistory(strconv.Itoa(i)); found != (i != 1) {
			t.Fatalf("answer of project %d found = %t", i, found)
		}
	}
}

func TestModelCostHistoryKeepsTheAnswersOfTheNewestProjects(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "history")
	store, err := newHistoryStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ensureDir(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "model-cost.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	for i := range maxModelCostProjects + 1 {
		project := strconv.Itoa(i)
		if err := store.SaveModelCostHistory(project, []byte(project)); err != nil {
			t.Fatal(err)
		}
		// The file times of one second are not distinct on each file system.
		if err := os.Chtimes(filepath.Join(dir, modelCostHistoryFile(project)), old, old.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range maxModelCostProjects + 1 {
		data, found := store.LoadModelCostHistory(strconv.Itoa(i))
		if found != (i > 0) || found && strings.TrimSpace(string(data)) != strconv.Itoa(i) {
			t.Fatalf("answer of project %d = %q, %t", i, data, found)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "model-cost.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the file of older releases stays: %v", err)
	}
}

func TestHistoryRecoveryResumesWithinByteBudget(t *testing.T) {
	store, err := newHistoryStore(filepath.Join(t.TempDir(), "history"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/work/a.jsonl", "/work/b.jsonl", "/work/c.jsonl"} {
		if err := store.SaveRecord(historyFixtureRecord(path)); err != nil {
			t.Fatal(err)
		}
	}
	after := ""
	seen := map[string]bool{}
	for pass := 1; pass <= 3; pass++ {
		budget := int64(1)
		records, next, _, _, _, err := store.RecoverRecords(context.Background(), after, &budget, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(records) != 1 || budget >= 0 {
			t.Fatalf("pass %d: records=%d remaining=%d", pass, len(records), budget)
		}
		if pass < 3 && (next == "" || next <= after) {
			t.Fatalf("pass %d did not advance a resumable cursor: after=%q next=%q", pass, after, next)
		}
		if pass == 3 && next != "" {
			t.Fatalf("completed recovery returned a further cursor: %q", next)
		}
		after = next
		for path := range records {
			seen[path] = true
		}
	}
	if len(seen) != 3 {
		t.Fatalf("resumed recovery saw %d records, want 3", len(seen))
	}
}
