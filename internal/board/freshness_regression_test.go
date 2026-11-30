package board

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestNewGenerationReplacesAnOlderFreshnessClock(t *testing.T) {
	ctx := context.Background()
	store := noticeStore(t)
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	first, err := store.CommitState(ctx, Acquisition{ProjectID: initial.ProjectID, Input: Input{Now: start}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFreshness(first, start.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	second, err := store.CommitState(ctx, Acquisition{ProjectID: initial.ProjectID, Input: Input{Now: start.Add(time.Minute), Results: []NamedResult{{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: start.Add(time.Minute)}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFreshness(second, start.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := store.Freshness(); got.Generation != second.Generation {
		t.Fatalf("older generation %d remained confirmed after publication %d", got.Generation, second.Generation)
	}
}

func TestUnconfirmedViewsOmitTheConfirmationClock(t *testing.T) {
	published := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	state := Snapshot{Generation: 1, PublishedAt: published, Input: Input{Now: published}}
	model := state.Project(DefaultConfig(), published.Add(time.Minute), "test")
	modelJSON, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	paneJSON, err := json.Marshal(ProjectPane(model))
	if err != nil {
		t.Fatal(err)
	}
	pageJSON, err := json.Marshal(buildPageModel(model))
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"model": string(modelJSON), "pane": string(paneJSON), "page": string(pageJSON)} {
		if strings.Contains(data, "confirmed_at") {
			t.Fatalf("%s invents a confirmation clock: %s", name, data)
		}
	}
}
