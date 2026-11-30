package board

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAgyReproConfirmedAtMarshalsYear0001WhenUnconfirmed(t *testing.T) {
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
	for name, raw := range map[string]string{
		"Model":     string(modelJSON),
		"PaneModel": string(paneJSON),
		"pageModel": string(pageJSON),
	} {
		if strings.Contains(raw, `"confirmed_at":"0001-01-01T00:00:00Z"`) {
			t.Errorf("REPRODUCED P1: %s marshals unconfirmed ConfirmedAt as year 0001: %s", name, raw)
		}
	}
}

func TestAgyReproWriteFreshnessRefusesNewerGenerationWhenOlderHadLaterClock(t *testing.T) {
	ctx := context.Background()
	store := noticeStore(t)
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	s1, err := store.CommitState(ctx, Acquisition{ProjectID: initial.ProjectID, Input: Input{Now: t0}})
	if err != nil {
		t.Fatal(err)
	}
	// Gen 1 got a stamp slightly ahead (e.g. NTP step back before gen 2).
	if err := store.WriteFreshness(s1, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	s2, err := store.CommitState(ctx, Acquisition{
		ProjectID: initial.ProjectID,
		Input: Input{
			Now: t0.Add(time.Minute),
			Results: []NamedResult{{
				Name:   "beads",
				Result: Result{Status: StatusOK, ObservedAt: t0.Add(time.Minute)},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFreshness(s2, t0.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	got := store.Freshness()
	if got.Generation != s2.Generation {
		t.Fatalf("REPRODUCED P1: WriteFreshness for gen %d returned nil but left gen %d stamp (%+v) on disk", s2.Generation, got.Generation, got)
	}
}
