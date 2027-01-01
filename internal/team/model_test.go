package team

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestEnsureRecordAppendsModelChangesAndReadsThemAtTime(t *testing.T) {
	root := initializedRoot(t)
	record := testRecord(root, "alpha")
	record.Coordinator = "coordinator"
	record.Coders = []Seat{{Handle: "alpha-1", Program: "claude", Model: "coder-old", Worktree: record.Repo}}
	created, _ := time.Parse(time.RFC3339, record.CreatedUTC)
	clock := created.Add(time.Hour)
	oldClock := modelHistoryClock
	modelHistoryClock = func() time.Time { return clock }
	t.Cleanup(func() { modelHistoryClock = oldClock })

	if err := EnsureRecord(root, record); err != nil {
		t.Fatal(err)
	}
	records, err := List(root)
	if err != nil || len(records) != 1 {
		t.Fatalf("List() = %#v, %v", records, err)
	}
	stored := records[0]
	if len(stored.Lead.Models) != 1 || stored.Lead.Models[0] != (SeatModel{Model: record.Lead.Model, Since: record.CreatedUTC}) {
		t.Fatalf("initial model history = %#v", stored.Lead.Models)
	}
	if len(stored.Coders) != 1 || len(stored.Coders[0].Models) != 1 || stored.Coders[0].Models[0].Model != "coder-old" {
		t.Fatalf("initial coder model history = %#v", stored.Coders[0].Models)
	}
	path := filepath.Join(root, layerDir, "teams", "alpha.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureRecord(root, stored); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("same model rewrote the record")
	}

	changed := stored
	changed.Lead.Model = "claude-next"
	// Callers change only Model. The package owns the history list.
	changed.Lead.Models = nil
	changed.Coders = slices.Clone(stored.Coders)
	changed.Coders[0].Model = "coder-new"
	changed.Coders[0].Models = nil
	clock = created.Add(2 * time.Hour)
	if err := EnsureRecord(root, changed); err != nil {
		t.Fatal(err)
	}
	records, err = List(root)
	if err != nil {
		t.Fatal(err)
	}
	stored = records[0]
	if stored.Coordinator != "coordinator" {
		t.Fatalf("model rewrite cleared coordinator: %#v", stored)
	}
	if len(stored.Lead.Models) != 2 || stored.Lead.Models[0] != (SeatModel{Model: record.Lead.Model, Since: record.CreatedUTC}) || stored.Lead.Models[1] != (SeatModel{Model: "claude-next", Since: clock.Format(time.RFC3339)}) {
		t.Fatalf("changed model history = %#v", stored.Lead.Models)
	}
	if len(stored.Coders[0].Models) != 2 || stored.Coders[0].Models[0].Model != "coder-old" || stored.Coders[0].Models[1].Model != "coder-new" {
		t.Fatalf("changed coder model history = %#v", stored.Coders[0].Models)
	}
	for _, tc := range []struct {
		name  string
		at    time.Time
		model string
		ok    bool
	}{
		{"before creation", created.Add(-time.Second), "", false},
		{"creation", created, record.Lead.Model, true},
		{"between changes", created.Add(time.Hour), record.Lead.Model, true},
		{"change", clock, "claude-next", true},
		{"after change", clock.Add(time.Hour), "claude-next", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model, ok := ModelAt(stored.Lead, tc.at)
			if model != tc.model || ok != tc.ok {
				t.Fatalf("ModelAt() = %q, %v; want %q, %v", model, ok, tc.model, tc.ok)
			}
		})
	}
	before, _ = os.ReadFile(path)
	if err := EnsureRecord(root, stored); err != nil {
		t.Fatal(err)
	}
	after, _ = os.ReadFile(path)
	if !bytes.Equal(before, after) || len(stored.Lead.Models) != 2 {
		t.Fatal("same-model replay changed history")
	}
}

func TestEnsureRecordRefusesCallerHistoryAndPreservesOldRecord(t *testing.T) {
	root := initializedRoot(t)
	record := testRecord(root, "alpha")
	record.Lead.Models = []SeatModel{{Model: "caller-model", Since: record.CreatedUTC}}
	if err := EnsureRecord(root, record); err == nil {
		t.Fatal("accepted caller-supplied initial history")
	}
	record.Lead.Models = nil
	if err := EnsureRecord(root, record); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, layerDir, "teams", "alpha.json")
	before, _ := os.ReadFile(path)
	changed := record
	changed.Lead.Model = "caller-model"
	changed.Lead.Models = []SeatModel{{Model: "caller-model", Since: record.CreatedUTC}}
	if err := EnsureRecord(root, changed); !errors.Is(err, ErrRecordExists) {
		t.Fatalf("caller history error = %v", err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("refused caller history rewrote the record")
	}
}

// PR #2121 review: a coder-only change must survive the no-op comparison and reload.
func TestEnsureRecordPersistsCoderOnlyModelChange(t *testing.T) {
	root := initializedRoot(t)
	record := testRecord(root, "alpha")
	record.Coders = []Seat{{Handle: "alpha-1", Program: "claude", Model: "coder-old", Worktree: record.Repo}}
	created, _ := time.Parse(time.RFC3339, record.CreatedUTC)
	oldClock := modelHistoryClock
	modelHistoryClock = func() time.Time { return created.Add(time.Hour) }
	t.Cleanup(func() { modelHistoryClock = oldClock })
	if err := EnsureRecord(root, record); err != nil {
		t.Fatal(err)
	}
	changed := record
	changed.Coders = slices.Clone(record.Coders)
	changed.Coders[0].Model = "coder-new"
	if err := EnsureRecord(root, changed); err != nil {
		t.Fatal(err)
	}
	records, err := List(root)
	if err != nil || len(records) != 1 {
		t.Fatalf("List() = %#v, %v", records, err)
	}
	models := records[0].Coders[0].Models
	if len(models) != 2 || models[0].Model != "coder-old" || models[1].Model != "coder-new" || models[1].Since != created.Add(time.Hour).Format(time.RFC3339) {
		t.Fatalf("persisted coder history = %#v", models)
	}
	if len(records[0].Lead.Models) != 1 {
		t.Fatalf("coder-only change also changed lead history: %#v", records[0].Lead.Models)
	}
}

func TestCurrentModelMustMatchHistoryAndLeadCannotClear(t *testing.T) {
	root := initializedRoot(t)
	record := testRecord(root, "alpha")
	if err := EnsureRecord(root, record); err != nil {
		t.Fatal(err)
	}
	cleared := record
	cleared.Lead.Model = ""
	if err := EnsureRecord(root, cleared); err == nil {
		t.Fatal("cleared the required lead model")
	}
	record.Lead.Models = []SeatModel{{Model: "not-the-current-model", Since: record.CreatedUTC}}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeRecord(data); err == nil {
		t.Fatal("accepted a model-history tail that differs from Seat.Model")
	}
}

func TestModelAtRejectsNonMonotonicAndEmptyModels(t *testing.T) {
	created := time.Date(2026, 12, 9, 20, 0, 0, 0, time.UTC)
	seat := Seat{Models: []SeatModel{
		{Model: "model-b", Since: created.Add(time.Hour).Format(time.RFC3339)},
		{Model: "model-a", Since: created.Format(time.RFC3339)},
	}}
	if model, ok := ModelAt(seat, created.Add(2*time.Hour)); model != "" || ok {
		t.Fatalf("non-monotonic history = %q, %v; want unknown", model, ok)
	}
	seat = Seat{Models: []SeatModel{
		{Model: "model-a", Since: created.Format(time.RFC3339)},
		{Model: "", Since: created.Add(time.Hour).Format(time.RFC3339)},
	}}
	if model, ok := ModelAt(seat, created.Add(30*time.Minute)); model != "model-a" || !ok {
		t.Fatalf("model before unset = %q, %v", model, ok)
	}
	if model, ok := ModelAt(seat, created.Add(time.Hour)); model != "" || ok {
		t.Fatalf("unset model = %q, %v; want unknown", model, ok)
	}
}

func TestOldRecordModelHistoryIsBackfilledOnlyInMemory(t *testing.T) {
	root := initializedRoot(t)
	record := testRecord(root, "alpha")
	with := filepath.Join(root, layerDir, "teams")
	if err := os.MkdirAll(with, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(with, "alpha.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	records, err := List(root)
	if err != nil || len(records) != 1 || len(records[0].Lead.Models) != 1 {
		t.Fatalf("old record read = %#v, %v", records, err)
	}
	created, _ := time.Parse(time.RFC3339, record.CreatedUTC)
	if model, ok := ModelAt(records[0].Lead, created.Add(-time.Second)); model != "" || ok {
		t.Fatalf("old record before creation = %q, %v", model, ok)
	}
	if model, ok := ModelAt(records[0].Lead, created); model != record.Lead.Model || !ok {
		t.Fatalf("old record at creation = %q, %v", model, ok)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(data, after) {
		t.Fatal("reading an old record rewrote its bytes")
	}
}

// A valid earlier entry must not hide a corrupt later entry.
func TestModelAtRejectsCorruptHistory(t *testing.T) {
	created := time.Date(2026, 12, 9, 20, 0, 0, 0, time.UTC)
	seat := Seat{Models: []SeatModel{
		{Model: "model-a", Since: created.Format(time.RFC3339)},
		{Model: "model-b", Since: "not-a-time"},
	}}
	model, ok := ModelAt(seat, created.Add(time.Hour))
	if model != "" || ok {
		t.Fatalf("ModelAt() with corrupt history = %q, %v; want unknown", model, ok)
	}
}
