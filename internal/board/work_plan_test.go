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
			{
				ID:             "#3317",
				Title:          "outside repair",
				Stage:          plan.Rework,
				ExternalAuthor: "contributor",
				Since:          computedAt.Add(-15 * time.Minute),
				Class:          plan.Small,
				Priority:       plan.P2,
				Reviews:        1,
			},
		},
	}
	computed := plan.Compute(world)
	if err := planstore.Write(baseRoot, world, computed); err != nil {
		t.Fatalf("planstore.Write: %v", err)
	}

	cfg := DefaultConfig()
	cfg.LivenessWindow = 10 * time.Minute

	prRef, ok := GitHubRepoRef("acme/app", 3171)
	if !ok {
		t.Fatal("GitHubRepoRef")
	}
	freshNow := computedAt.Add(40 * time.Second)
	freshModel := Model{
		BaseRoot:    baseRoot,
		Config:      cfg,
		GeneratedAt: freshNow,
		Flow: []StageView{
			{ID: StageReady, Title: StageReady.Title(), CardIDs: []string{"card-nz4u"}},
			{ID: StageInReview, Title: StageInReview.Title(), CardIDs: []string{"card-3171"}},
		},
		Columns: []ColumnView{
			{ID: ColumnUnclaimed, Cards: []Card{
				{ID: "card-nz4u", Stage: StageReady, Items: []Item{{Ref: Ref{Kind: RefBead, ID: "nz4u"}}}},
				{ID: "card-3171", Stage: StageInReview, Items: []Item{{Ref: prRef}}},
			}},
		},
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
		plan.OrderSummary,
		"alice",
		"bob",
		plan.NoSeatLabel,
		"#3171 empty board",
		"nz4u task size",
		"#3317 outside repair",
		"From: snapshot 42, 40 s old. Advice only.",
	}
	for _, move := range computed.Moves {
		wantBoth = append(wantBoth, move.Because.Summary())
	}
	for _, needle := range wantBoth {
		if !strings.Contains(htmlStr, needle) {
			t.Errorf("fresh HTML missing %q", needle)
		}
		if !strings.Contains(textStr, needle) {
			t.Errorf("fresh text missing %q\ntext:\n%s", needle, textStr)
		}
	}
	// Unknowns fold into a closed <details> on the HTML page and stay concise in text.
	if !strings.Contains(htmlStr, `<details class="item-details work-fold work-plan-unknown"><summary>`) {
		t.Errorf("fresh HTML missing closed details disclosure for unknown items")
	}
	if !strings.Contains(textStr, "Not known:") {
		t.Errorf("fresh text missing Not known section:\n%s", textStr)
	}
	// Item names link to their PR or stage column on the HTML page.
	if !strings.Contains(htmlStr, `href="https://github.com/acme/app/pull/3171"`) {
		t.Errorf("fresh HTML missing PR link for #3171")
	}
	if !strings.Contains(htmlStr, `href="#work-ready"`) {
		t.Errorf("fresh HTML missing card stage link for nz4u")
	}
	// Order text and reviewer/open-build tie-breakers must not repeat on every row.
	for _, unwanted := range []string{"first by priority and the time it still needs", "this seat sends back", "open builds 0"} {
		if strings.Contains(htmlStr, unwanted) {
			t.Errorf("fresh HTML unexpectedly repeated %q", unwanted)
		}
		if strings.Contains(textStr, unwanted) {
			t.Errorf("fresh text unexpectedly repeated %q\ntext:\n%s", unwanted, textStr)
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

// Regression for PR #3326 review finding: plan.Unknown.Field values starting
// with "account." can hold private home paths; neither HTML nor text may leak
// them.
func TestWorkPlanRedactsPrivateAccountUnknownPaths(t *testing.T) {
	baseRoot := t.TempDir()
	project, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		t.Fatalf("StableTreeIdentity: %v", err)
	}
	computedAt := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	privatePath := "/private/home/user/.codex"
	harnessAccount := "foo@" + privatePath
	seatA := plan.SeatID("host1", "s1", "alice")
	seatB := plan.SeatID("host1", "s1", "bob")
	world := plan.World{
		Project:    project,
		Host:       "host1",
		Now:        computedAt,
		Generation: 7,
		Seats: []plan.Seat{
			{Host: "host1", Session: "s1", Handle: "alice", Workers: 1, Account: privatePath},
			{Host: "host1", Session: "s1", Handle: "bob", Workers: 1, Account: harnessAccount},
		},
		Accounts: []plan.Account{
			{ID: harnessAccount, Windows: []plan.Window{{Name: "5h"}}},
		},
	}
	computed := plan.Plan{
		Project:    project,
		Generation: 7,
		ComputedAt: computedAt,
		Constraint: "no open work",
		Unknown: []plan.Unknown{
			{
				Field:  "account." + privatePath,
				Seat:   seatA,
				Effect: "this account has no usable usage window; no usage limit was counted",
			},
			{
				Field:  "account." + harnessAccount + ".5h",
				Seat:   seatB,
				Effect: "window reading missing; no usage limit was counted",
			},
		},
	}
	if err := planstore.Write(baseRoot, world, computed); err != nil {
		t.Fatalf("planstore.Write: %v", err)
	}

	labelKey := bytes.Repeat([]byte{0x42}, boardLabelKeySize)
	for _, tc := range []struct {
		name     string
		labelKey []byte
	}{
		{name: "with_label_key", labelKey: labelKey},
		{name: "without_label_key", labelKey: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Model{
				BaseRoot:    baseRoot,
				Config:      DefaultConfig(),
				GeneratedAt: computedAt.Add(30 * time.Second),
				labelKey:    tc.labelKey,
				Flow:        []StageView{{ID: StageReady, Title: StageReady.Title()}},
			}
			var htmlOut, textOut bytes.Buffer
			if err := WriteHTML(&htmlOut, m, ""); err != nil {
				t.Fatalf("WriteHTML: %v", err)
			}
			if err := WriteViewText(&textOut, m, "flow"); err != nil {
				t.Fatalf("WriteViewText: %v", err)
			}
			for face, rendered := range map[string]string{"HTML": htmlOut.String(), "text": textOut.String()} {
				if !strings.Contains(rendered, "this account has no usable usage window; no usage limit was counted") {
					t.Errorf("%s missing account unknown effect", face)
				}
				for _, leak := range []string{privatePath, "/private/home/user"} {
					if strings.Contains(rendered, leak) {
						t.Errorf("%s leaked private path %q", face, leak)
					}
				}
			}
		})
	}
}
