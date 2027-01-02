package board

import (
	"bytes"
	"os"
	"path/filepath"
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
				ID:         "nz4u",
				Title:      "task size",
				Stage:      plan.Ready,
				Since:      computedAt.Add(-20 * time.Minute),
				ReadySince: computedAt.Add(-80 * time.Hour),
				Class:      plan.SizeUnknown,
				Priority:   plan.P2,
				Reviews:    1,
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
		Generation:  42,
		GeneratedAt: freshNow,
		Flow: []StageView{
			{ID: StageReady, Title: StageReady.Title(), CardIDs: []string{"card-nz4u"}},
			{ID: StageInReview, Title: StageInReview.Title(), CardIDs: []string{"card-3171"}},
		},
		Columns: []ColumnView{
			{ID: ColumnUnclaimed, Cards: []Card{
				{ID: "card-nz4u", Stage: StageReady, Items: []Item{{Ref: Ref{Kind: RefBead, ID: "nz4u"}}}},
				{ID: "card-3171", Stage: StageInReview, Items: []Item{{
					Ref:      prRef,
					State:    StateActive,
					Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}},
				}}},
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
		"Review times are starting values: 0 of 5 measured reviews (S, M).",
		"Review pass rates are starting values: 0 of 5 measured reviews (S, M).",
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
	if len(computed.ProjectLines()) == 0 {
		t.Fatal("expected ProjectLines for ready item waiting over 72 hours")
	}
	wantBoth = append(wantBoth, computed.ProjectLines()...)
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
	// Plan items link to a real PR or card. Stage-only matches stay plain text.
	if !strings.Contains(htmlStr, `href="https://github.com/acme/app/pull/3171" title="#3171 empty board"`) {
		t.Errorf("fresh HTML missing PR link or tooltip for #3171")
	}
	if !strings.Contains(htmlStr, `<span class="work-plan-item" title="nz4u task size">nz4u task size</span>`) || strings.Contains(htmlStr, `href="#work-ready" title="nz4u task size"`) {
		t.Errorf("fresh HTML should keep the stage-only plan item plain with its tooltip")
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

	// When the board generation moves ahead of the stored world, keep the plan
	// text and age but omit card-derived links so older IDs cannot mislink.
	changedGenModel := freshModel
	changedGenModel.Generation = 43
	var changedGenHTML bytes.Buffer
	if err := WriteHTML(&changedGenHTML, changedGenModel, ""); err != nil {
		t.Fatalf("WriteHTML changed generation: %v", err)
	}
	changedGenStr := changedGenHTML.String()
	pIdx := strings.Index(changedGenStr, `id="work-plan"`)
	cIdx := strings.Index(changedGenStr, `class="work-cols"`)
	if pIdx < 0 || cIdx <= pIdx {
		t.Fatalf("changed generation HTML missing work-plan section: pIdx=%d cIdx=%d", pIdx, cIdx)
	}
	planSection := changedGenStr[pIdx:cIdx]
	if !strings.Contains(planSection, "From: snapshot 42, 40 s old. Advice only.") {
		t.Errorf("changed generation HTML missing stored snapshot age")
	}
	if strings.Contains(planSection, `href="https://github.com/acme/app/pull/3171"`) || strings.Contains(planSection, `href="#work-ready"`) {
		t.Errorf("changed generation HTML unexpectedly derived links from newer model")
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
				if !strings.Contains(rendered, "login, used by alice: this account has no usable usage window; no usage limit was counted") {
					t.Errorf("%s missing human-readable login unknown wording", face)
				}
				for _, leak := range []string{privatePath, "/private/home/user", "account.foo", "account./"} {
					if strings.Contains(rendered, leak) {
						t.Errorf("%s leaked %q", face, leak)
					}
				}
			}
		})
	}
}

// Regression for PR #3326 review finding: workPlanItemLinks must use
// planItemIDs, link only exact open pull requests, and never turn an issue or
// colliding "#N" across two repositories into an arbitrary /pull/ link.
func TestWorkPlanItemLinksDisambiguateReposAndSkipIssues(t *testing.T) {
	prA, _ := GitHubRepoRef("acme/alpha", 7)
	prB, _ := GitHubRepoRef("acme/beta", 7)
	issueRef, _ := GitHubRepoRef("acme/alpha", 8)
	m := Model{
		Columns: []ColumnView{
			{ID: ColumnUnclaimed, Cards: []Card{
				{ID: "card-a", Stage: StageInReview, Items: []Item{{Ref: prA, State: StateActive, Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}}}}},
				{ID: "card-b", Stage: StageInReview, Items: []Item{{Ref: prB, State: StateActive, Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}}}}},
				{ID: "card-issue", Stage: StageReady, Items: []Item{{Ref: issueRef, State: StateQueued, Evidence: []Evidence{{Field: "type", Value: "issue"}}}}},
			}},
		},
	}
	links := workPlanItemLinks(m)
	if _, exists := links["#7"]; exists {
		t.Errorf("ambiguous #7 should not be linked: %+v", links["#7"])
	}
	if got := links[prA.ID].href; got != "https://github.com/acme/alpha/pull/7" {
		t.Errorf("links[%q] = %q, want alpha PR", prA.ID, got)
	}
	if got := links[prB.ID].href; got != "https://github.com/acme/beta/pull/7" {
		t.Errorf("links[%q] = %q, want beta PR", prB.ID, got)
	}
	if got := links["#8"].href; strings.Contains(got, "/pull/") {
		t.Errorf("issue #8 linked as pull request: %q", got)
	}
}

func TestWorkPlanHonorsDispatchPlanOffAndSurvivesRefusedAmqrc(t *testing.T) {
	projectDir := t.TempDir()
	baseRoot := filepath.Join(projectDir, ".agent-mail")
	if err := os.Mkdir(baseRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	project, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		t.Fatalf("StableTreeIdentity: %v", err)
	}
	computedAt := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	world := plan.World{Project: project, Host: "host1", Now: computedAt, Generation: 9}
	if err := planstore.Write(baseRoot, world, plan.Compute(world)); err != nil {
		t.Fatalf("planstore.Write: %v", err)
	}
	m := Model{
		BaseRoot:    baseRoot,
		Config:      DefaultConfig(),
		GeneratedAt: computedAt.Add(15 * time.Second),
		Flow:        []StageView{{ID: StageReady, Title: StageReady.Title()}},
	}
	rcPath := filepath.Join(projectDir, ".amqrc")

	// dispatch.plan = "off" hides the stored plan in both HTML and text.
	if err := os.WriteFile(rcPath, []byte(`{"root":".agent-mail","dispatch":{"plan":"off"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var offHTML, offText bytes.Buffer
	if err := WriteHTML(&offHTML, m, ""); err != nil {
		t.Fatalf("WriteHTML off: %v", err)
	}
	if err := WriteViewText(&offText, m, "flow"); err != nil {
		t.Fatalf("WriteViewText off: %v", err)
	}
	if strings.Contains(offHTML.String(), `id="work-plan"`) || strings.Contains(offText.String(), "Now limited by:") {
		t.Fatalf("dispatch.plan=off unexpectedly rendered stored plan")
	}

	// A refused dispatch.plan edit never crashes page or text rendering.
	if err := os.WriteFile(rcPath, []byte(`{"root":".agent-mail","dispatch":{"plan":"follow"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var refusedHTML, refusedText bytes.Buffer
	if err := WriteHTML(&refusedHTML, m, ""); err != nil {
		t.Fatalf("WriteHTML refused: %v", err)
	}
	if err := WriteViewText(&refusedText, m, "flow"); err != nil {
		t.Fatalf("WriteViewText refused: %v", err)
	}
	if !strings.Contains(refusedHTML.String(), `id="work-plan"`) || !strings.Contains(refusedText.String(), "Now limited by:") {
		t.Fatalf("refused dispatch.plan edit unexpectedly failed to render stored plan")
	}
}
