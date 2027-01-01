package board

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/planstore"
)

func TestWorkPlanRendersStoredPlanStaleAndMissing(t *testing.T) {
	baseRoot := t.TempDir()
	project, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		t.Fatalf("StableTreeIdentity: %v", err)
	}
	computedAt := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	seatB := plan.SeatID("host1", "s1", "bob")
	world := plan.World{
		Project:    project,
		Host:       "host1",
		Now:        computedAt,
		Generation: 42,
		Seats: []plan.Seat{
			{Host: "host1", Session: "s1", Handle: "alice", Workers: 1},
			{Host: "host1", Session: "s1", Handle: "bob", Workers: 1},
		},
		Items: []plan.Item{
			{
				ID:       "#3171",
				Title:    "empty board",
				Stage:    plan.Review,
				Holder:   seatB,
				Authors:  []string{seatB},
				Since:    computedAt.Add(-38 * time.Minute),
				Class:    plan.Small,
				Priority: plan.P1,
				Reviews:  1,
			},
			{
				ID:       "nz4u",
				Title:    "task size",
				Stage:    plan.Ready,
				Since:    computedAt.Add(-20 * time.Minute),
				Class:    plan.SizeUnknown,
				Priority: plan.P2,
				Reviews:  1,
			},
		},
	}
	computed := plan.Compute(world)
	if err := planstore.Write(baseRoot, world, computed); err != nil {
		t.Fatalf("planstore.Write: %v", err)
	}

	cfg := DefaultConfig()
	cfg.LivenessWindow = 10 * time.Minute

	freshNow := computedAt.Add(40 * time.Second)
	freshModel := Model{
		BaseRoot:    baseRoot,
		Config:      cfg,
		GeneratedAt: freshNow,
		Flow:        []StageView{{ID: StageReady, Title: StageReady.Title()}},
	}

	var freshHTML bytes.Buffer
	if err := WriteHTML(&freshHTML, freshModel, ""); err != nil {
		t.Fatalf("WriteHTML fresh: %v", err)
	}
	htmlStr := freshHTML.String()
	planIdx := strings.Index(htmlStr, `id="work-plan"`)
	colsIdx := strings.Index(htmlStr, `class="work-cols"`)
	if planIdx < 0 || colsIdx < 0 || planIdx >= colsIdx {
		t.Fatalf("expected work-plan section above work-cols: planIdx=%d colsIdx=%d", planIdx, colsIdx)
	}

	var freshText bytes.Buffer
	if err := WriteViewText(&freshText, freshModel, "flow"); err != nil {
		t.Fatalf("WriteViewText fresh: %v", err)
	}
	textStr := freshText.String()

	wantBoth := []string{
		"Now limited by:",
		computed.Constraint,
		"Open now:",
		"build 1",
		"up to 2 per worker",
		"review 1",
		"alice",
		"bob",
		"#3171 empty board",
		"nz4u task size",
		"Not known:",
		"From: snapshot 42, 40 s old. Advice only.",
	}
	for _, move := range computed.Moves {
		wantBoth = append(wantBoth, move.Because.String())
	}
	for _, needle := range wantBoth {
		if !strings.Contains(htmlStr, needle) {
			t.Errorf("fresh HTML missing %q", needle)
		}
		if !strings.Contains(textStr, needle) {
			t.Errorf("fresh text missing %q\ntext:\n%s", needle, textStr)
		}
	}
	if strings.Contains(htmlStr, "This plan is ") || strings.Contains(textStr, "This plan is ") {
		t.Errorf("fresh plan unexpectedly showed stale notice")
	}

	// Stale stored plan shows the stale-age notice in both HTML and text without failing render.
	staleModel := freshModel
	staleModel.GeneratedAt = computedAt.Add(2 * time.Hour)
	var staleHTML, staleText bytes.Buffer
	if err := WriteHTML(&staleHTML, staleModel, ""); err != nil {
		t.Fatalf("WriteHTML stale: %v", err)
	}
	if err := WriteViewText(&staleText, staleModel, "flow"); err != nil {
		t.Fatalf("WriteViewText stale: %v", err)
	}
	staleWant := "This plan is 2.0 h old. Check that amq-board sync --watch runs."
	if !strings.Contains(staleHTML.String(), staleWant) {
		t.Errorf("stale HTML missing %q", staleWant)
	}
	if !strings.Contains(staleText.String(), staleWant) {
		t.Errorf("stale text missing %q\ntext:\n%s", staleWant, staleText.String())
	}

	// Missing plan omits the section gracefully without failing render.
	missingModel := freshModel
	missingModel.BaseRoot = t.TempDir()
	var missingHTML, missingText bytes.Buffer
	if err := WriteHTML(&missingHTML, missingModel, ""); err != nil {
		t.Fatalf("WriteHTML missing: %v", err)
	}
	if err := WriteViewText(&missingText, missingModel, "flow"); err != nil {
		t.Fatalf("WriteViewText missing: %v", err)
	}
	if strings.Contains(missingHTML.String(), `id="work-plan"`) {
		t.Errorf("missing plan HTML unexpectedly rendered work-plan")
	}
	if strings.Contains(missingText.String(), "Now limited by:") {
		t.Errorf("missing plan text unexpectedly rendered plan:\n%s", missingText.String())
	}
}
