package board

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/planstore"
)

func TestWorkCardNextStepUsesStoredPlanAndPRDestination(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	baseRoot := t.TempDir()
	project, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		t.Fatalf("StableTreeIdentity: %v", err)
	}
	builder := plan.SeatID("host1", "s1", "alice")
	reviewer := plan.SeatID("host1", "s1", "bob")
	world := plan.World{
		Project: project, Host: "host1", Now: now, Generation: 7,
		Seats: []plan.Seat{
			{Host: "host1", Session: "s1", Handle: "alice", Workers: 1},
			{Host: "host1", Session: "s1", Handle: "bob", Workers: 1},
		},
	}
	stored := plan.Plan{
		Project: project, Generation: 7, ComputedAt: now, Constraint: "review capacity",
		Moves: []plan.Move{
			{Seat: reviewer, Verb: plan.Inspect, Item: "#3171", Because: plan.Reason{Text: "handoff names the reviewer"}},
			{Seat: builder, Verb: plan.Repair, Item: "#3317", Because: plan.Reason{Text: "requested changes recorded"}},
		},
	}
	if err := planstore.Write(baseRoot, world, stored); err != nil {
		t.Fatalf("planstore.Write: %v", err)
	}
	reviewRef, _ := GitHubRepoRef("acme/app", 3171)
	reworkRef, _ := GitHubRepoRef("acme/app", 3317)
	m := Model{
		BaseRoot: baseRoot, Config: DefaultConfig(), Generation: 7, GeneratedAt: now,
		Flow: []StageView{{ID: StageInReview, Title: StageInReview.Title(), CardIDs: []string{"review", "rework"}}},
		Columns: []ColumnView{{ID: ColumnUnclaimed, Cards: []Card{
			{ID: "review", Title: "Review handoff", Stage: StageInReview, Owners: []Owner{{Kind: OwnerAgent, Handle: "alice", Session: "s1"}}, Items: []Item{{Ref: reviewRef, State: StateActive, Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}, {Field: "reviewDecision", Value: "REVIEW_REQUIRED"}}}}},
			{ID: "rework", Title: "Requested changes", Stage: StageBlocked, Owners: []Owner{{Kind: OwnerAgent, Handle: "alice", Session: "s1"}}, Items: []Item{{Ref: reworkRef, State: StateActive, Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}, {Field: "reviewDecision", Value: "CHANGES_REQUESTED"}}}}},
		}}},
	}
	page := buildWorkViewPage(m, false)
	cards := page.Columns[2].Cards
	if got, want := cards[0].Next, "Next: bob, review."; got != want {
		t.Errorf("review next = %q, want %q", got, want)
	}
	if got, want := cards[1].Next, "Next: alice, rework."; got != want {
		t.Errorf("rework next = %q, want %q", got, want)
	}
	if details := strings.Join(cards[0].Details, "\n"); !strings.Contains(details, "Stored plan reason: handoff names the reviewer") {
		t.Errorf("stored plan reason is not in Details:\n%s", details)
	}
	for i, want := range []string{"https://github.com/acme/app/pull/3171", "https://github.com/acme/app/pull/3317"} {
		if got := cards[i].Destination.Href; got != want {
			t.Errorf("card %d destination = %q, want %q", i, got, want)
		}
		if !cards[i].Destination.External {
			t.Errorf("card %d PR destination is not external", i)
		}
	}
	var text strings.Builder
	if err := WriteViewText(&text, m, "flow"); err != nil {
		t.Fatalf("WriteViewText: %v", err)
	}
	for _, want := range []string{
		"Next: bob, review.",
		"Open PR #3171: https://github.com/acme/app/pull/3171",
		"Next: alice, rework.",
		"Open PR #3317: https://github.com/acme/app/pull/3317",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("terminal flow misses %q:\n%s", want, text.String())
		}
	}
}

func TestWorkCardOwnerQuestionHasRecordedWaitAndOneAnswer(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	m := Model{
		Config: DefaultConfig(), GeneratedAt: now,
		Flow: []StageView{{ID: StageInProgress, Title: StageInProgress.Title(), CardIDs: []string{"question"}}},
		Columns: []ColumnView{{ID: ColumnUnclaimed, Cards: []Card{{
			ID: "question", Title: "Release choice", Stage: StageInProgress, Flags: []Flag{FlagNeedsYou},
		}}}},
		Inbox: Inbox{Items: []OwnerItem{{
			ID: "question", Kind: "question", Title: "Publish now or wait?", IfLater: "The release stays blocked.", Since: now.Add(-2 * time.Hour),
		}}},
	}
	var out bytes.Buffer
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatalf("WriteHTML: %v", err)
	}
	html := out.String()
	for _, want := range []string{
		"Waits for you",
		"Next: you, answer — Publish now or wait?",
		"If you wait: The release stays blocked.",
		"asked 2 h ago",
		`class="work-card-action" href="#inbox"`,
		"Answer in Inbox",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("question card missing %q", want)
		}
	}
	start := strings.Index(html, `<h3>Release choice</h3>`)
	if start < 0 {
		t.Fatal("question card not rendered")
	}
	end := strings.Index(html[start:], "</article>")
	if end < 0 {
		t.Fatal("question card has no article end")
	}
	card := html[start : start+end]
	if got := strings.Count(card, `href="#inbox"`); got != 1 {
		t.Errorf("question card has %d Inbox destinations, want one: %s", got, card)
	}
	if !strings.Contains(card, `<summary>Details</summary>`) || !strings.Contains(card, `Full title: Release choice`) {
		t.Errorf("question card omits native details or its full title: %s", card)
	}
	for _, forbidden := range []string{`<form`, `type="radio"`, `data-answer`, `passkey`, `Undo`, `Retry`} {
		if strings.Contains(card, forbidden) {
			t.Errorf("question card duplicates Inbox answer surface %q: %s", forbidden, card)
		}
	}
	var text strings.Builder
	if err := WriteViewText(&text, m, "flow"); err != nil {
		t.Fatalf("WriteViewText: %v", err)
	}
	for _, want := range []string{"Next: you, answer — Publish now or wait?", "If you wait: The release stays blocked.", "asked 2 h ago", "Answer in Inbox"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("terminal flow misses %q:\n%s", want, text.String())
		}
	}
}

func TestWorkCardNextStepUsesRecordedRequestStateWithoutPlan(t *testing.T) {
	pendingRef, _ := GitHubRepoRef("acme/app", 4001)
	reworkRef, _ := GitHubRepoRef("acme/app", 4002)
	m := Model{
		Config: DefaultConfig(),
		Flow:   []StageView{{ID: StageInReview, Title: StageInReview.Title(), CardIDs: []string{"pending", "rework"}}},
		Columns: []ColumnView{{ID: ColumnUnclaimed, Cards: []Card{
			{ID: "pending", Title: "Pending review", Stage: StageInReview, Refs: []Ref{pendingRef}, Items: []Item{{Ref: pendingRef, State: StateActive, Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}, {Field: "reviewDecision", Value: "REVIEW_REQUIRED"}}}}},
			{ID: "rework", Title: "Rework", Stage: StageInReview, Owners: []Owner{{Kind: OwnerAgent, Handle: "alice"}}, Items: []Item{{Ref: reworkRef, State: StateActive, Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}, {Field: "reviewDecision", Value: "CHANGES_REQUESTED"}}}}},
		}}},
		Requests: RequestView{Recent: []Request{{
			Open:       true,
			Message:    Message{Kind: format.KindReviewRequest, Context: map[string]any{boardcontract.HandoffKey: map[string]any{"pull_request": "https://github.com/acme/app/pull/4001"}}},
			Recipients: []RequestRecipient{{Handle: "bob"}},
		}}},
	}
	cards := buildWorkPage(m, false).Columns[2].Cards
	if got, want := cards[0].Next, "Next: bob, review."; got != want {
		t.Errorf("recorded pending review = %q, want %q", got, want)
	}
	if got, want := cards[1].Next, "Next: alice, rework."; got != want {
		t.Errorf("recorded rework = %q, want %q", got, want)
	}
	if cards[1].You || cards[1].Wait.Question != "" {
		t.Errorf("denied card still waits for you: %+v", cards[1])
	}
	if details := strings.Join(cards[1].Details, "\n"); !strings.Contains(details, "Outcome: changes requested.") {
		t.Errorf("denied card omits its recorded outcome:\n%s", details)
	}
}

func TestWorkCardNextStepRecordedFallbacks(t *testing.T) {
	t.Run("ready owner", func(t *testing.T) {
		m := Model{
			Flow:    []StageView{{ID: StageReady, Title: StageReady.Title(), CardIDs: []string{"ready"}}},
			Columns: []ColumnView{{ID: ColumnUnclaimed, Cards: []Card{{ID: "ready", Title: "Ready work", Stage: StageReady, Owners: []Owner{{Kind: OwnerAgent, Handle: "alice"}}}}}},
		}
		card := buildWorkPage(m, false).Columns[0].Cards[0]
		if got, want := card.Next, "Next: alice, start this card."; got != want {
			t.Errorf("next = %q, want %q", got, want)
		}
		if card.Destination.Href != "" {
			t.Errorf("ready card links back to its own list: %q", card.Destination.Href)
		}
	})
	t.Run("stopped agent", func(t *testing.T) {
		m := Model{
			Stations: []Station{{Handle: "alice", State: StationStalled}},
			Flow:     []StageView{{ID: StageInProgress, Title: StageInProgress.Title(), CardIDs: []string{"stopped"}}},
			Columns:  []ColumnView{{ID: ColumnUnclaimed, Cards: []Card{{ID: "stopped", Title: "Stopped work", Stage: StageInProgress, Owners: []Owner{{Kind: OwnerAgent, Handle: "alice"}}}}}},
		}
		card := buildWorkPage(m, false).Columns[1].Cards[0]
		if got, want := card.Next, "Next: alice, check the recorded agent state: stalled."; got != want {
			t.Errorf("next = %q, want %q", got, want)
		}
		if want := "#team-list-" + strings.TrimPrefix(stationPlateID("", "alice"), "station-"); card.AgentHref != want {
			t.Errorf("agent destination = %q, want %q", card.AgentHref, want)
		}
		var text strings.Builder
		if err := WriteViewText(&text, m, "flow"); err != nil {
			t.Fatalf("WriteViewText: %v", err)
		}
		if !strings.Contains(text.String(), card.Next) {
			t.Errorf("terminal drops the stopped agent next step:\n%s", text.String())
		}
	})
	t.Run("approved green", func(t *testing.T) {
		ref, _ := GitHubRepoRef("acme/app", 4003)
		m := Model{
			Flow:    []StageView{{ID: StageInReview, Title: StageInReview.Title(), CardIDs: []string{"merge"}}},
			Columns: []ColumnView{{ID: ColumnUnclaimed, Cards: []Card{{ID: "merge", Title: "Merge", Stage: StageInReview, Items: []Item{{Ref: ref, State: StateActive, Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}, {Field: "reviewDecision", Value: "APPROVED"}, {Field: "checks", Value: "SUCCESS"}}}}}}}},
		}
		card := buildWorkPage(m, false).Columns[2].Cards[0]
		if got, want := card.Next, "Next: merge gate."; got != want {
			t.Errorf("next = %q, want %q", got, want)
		}
		if details := strings.Join(card.Details, "\n"); !strings.Contains(details, "Responsible actor not recorded") {
			t.Errorf("approved green card has no recorded merger:\n%s", details)
		}
	})
}

func TestWorkCardNextStepExplicitlyUnknownWithoutRecordedFact(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	m := Model{
		Config: DefaultConfig(), GeneratedAt: now,
		Flow: []StageView{{ID: StageReady, Title: StageReady.Title(), CardIDs: []string{"ready"}}},
		Columns: []ColumnView{{ID: ColumnUnclaimed, Cards: []Card{{
			ID: "ready", Title: "Unplanned work", Stage: StageReady,
		}}}},
	}
	card := buildWorkPage(m, false).Columns[0].Cards[0]
	if card.Next != "" {
		t.Errorf("unknown next step is on the card face: %q", card.Next)
	}
	if card.Destination.Href != "" {
		t.Errorf("unknown card links back to its own list: %q", card.Destination.Href)
	}
	details := strings.Join(card.Details, "\n")
	for _, want := range []string{"Next move not recorded", "Responsible actor not recorded", "Full title: Unplanned work", "Card ID: ready"} {
		if !strings.Contains(details, want) {
			t.Errorf("details miss %q:\n%s", want, details)
		}
	}
	var out bytes.Buffer
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatalf("WriteHTML: %v", err)
	}
	cardHTML := sourceBlock(t, out.String(), `id="`+workCardAnchor("ready")+`"`, "</article>")
	for _, forbidden := range []string{`<p class="work-next">`, `<p class="work-actor">`, `<a class="work-card-action"`, `href="#work-ready"`} {
		if strings.Contains(cardHTML, forbidden) {
			t.Errorf("unknown card face contains %q: %s", forbidden, cardHTML)
		}
	}
	if !strings.Contains(cardHTML, `<summary>Details</summary>`) || !strings.Contains(cardHTML, "Next move not recorded") {
		t.Errorf("unknown facts are not kept in native Details: %s", cardHTML)
	}
}
