package board

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestWorkRunningAgentLinksToStationWithoutSameListAction(t *testing.T) {
	m := Model{
		Config:      DefaultConfig(),
		GeneratedAt: time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC),
		Stations:    []Station{{Handle: "alice", Session: "s", State: StationWorking}},
		Flow:        []StageView{{ID: StageInProgress, Title: StageInProgress.Title(), CardIDs: []string{"running"}}},
		Columns: []ColumnView{{ID: ColumnUnclaimed, Cards: []Card{{
			ID: "running", Title: "Running work", Stage: StageInProgress,
			Owners: []Owner{{Kind: OwnerAgent, Handle: "alice", Session: "s"}},
		}}}},
	}
	card := buildWorkPage(m, false).Columns[1].Cards[0]
	if card.Next != "" {
		t.Errorf("running agent card repeats its state as Next: %q", card.Next)
	}
	wantAgent := "#team-list-" + strings.TrimPrefix(stationPlateID("s", "alice"), "station-")
	if card.AgentHref != wantAgent {
		t.Errorf("agent destination = %q, want %q", card.AgentHref, wantAgent)
	}
	if card.Destination.Href != "" {
		t.Errorf("running card has a redundant same-page action: %+v", card.Destination)
	}
	var out bytes.Buffer
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatalf("WriteHTML: %v", err)
	}
	cardHTML := sourceBlock(t, out.String(), `id="`+workCardAnchor("running")+`"`, "</article>")
	if !strings.Contains(cardHTML, `<a class="work-agent-link" href="`+wantAgent+`">alice</a>`) {
		t.Errorf("agent name is not linked to its station: %s", cardHTML)
	}
	for _, forbidden := range []string{`<p class="work-next">`, `<a class="work-card-action"`, `href="#work-progress"`} {
		if strings.Contains(cardHTML, forbidden) {
			t.Errorf("running card contains %q: %s", forbidden, cardHTML)
		}
	}
}

func TestWorkQuestionBlockersUseInboxAndRealBlockerDestination(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	m := Model{
		Config:      DefaultConfig(),
		GeneratedAt: now,
		Flow: []StageView{
			{ID: StageBlocked, Title: StageBlocked.Title(), CardIDs: []string{"child", "direct"}},
			{ID: StageInProgress, Title: StageInProgress.Title(), CardIDs: []string{"parent"}},
		},
		Columns: []ColumnView{{ID: ColumnUnclaimed, Cards: []Card{
			{ID: "child", Title: "Build", Stage: StageBlocked, Items: []Item{{Ref: Ref{Kind: RefBead, ID: "child"}, Evidence: []Evidence{{Field: "open_blocker", Value: "parent"}}}}},
			{ID: "direct", Title: "Direct question", Stage: StageBlocked, Flags: []Flag{FlagNeedsYou}, Items: []Item{{Ref: Ref{Kind: RefBead, ID: "direct"}}}},
			{ID: "parent", Title: "Approve", Stage: StageInProgress, Flags: []Flag{FlagNeedsYou}, Items: []Item{{Ref: Ref{Kind: RefBead, ID: "parent"}}}},
		}}},
		Inbox: Inbox{Items: []OwnerItem{
			{ID: "parent", Kind: "question", Title: "Approve?"},
			{ID: "direct", Kind: "question", Title: "Choose directly?"},
		}},
	}
	page := buildWorkViewPage(m, true)
	if len(page.Blocked) != 2 {
		t.Fatalf("blocked cards = %d, want two", len(page.Blocked))
	}
	indirect := page.Blocked[0]
	if !indirect.Answer || indirect.Destination.Href != "#inbox" {
		t.Errorf("indirect blocker does not route to Inbox: %+v", indirect.workCard)
	}
	if got, want := indirect.Next, "Next: you, answer — Approve?"; got != want {
		t.Errorf("indirect next = %q, want %q", got, want)
	}
	if got, want := indirect.CauseHref, "#"+workCardAnchor("parent"); got != want {
		t.Errorf("blocker destination = %q, want %q", got, want)
	}
	direct := page.Blocked[1]
	if !direct.Answer || direct.Destination.Href != "#inbox" || direct.CauseHref != "" {
		t.Errorf("direct blocker has the wrong destinations: %+v", direct.workCard)
	}
	for _, card := range page.Blocked {
		for _, stage := range []Stage{StageReady, StageInProgress, StageInReview, StageBlocked} {
			if card.Destination.Href == "#"+workPlanStageAnchor(stage) {
				t.Errorf("%s links back to its own stage", card.cardID)
			}
		}
	}
	var text strings.Builder
	if err := WriteViewText(&text, m, "flow"); err != nil {
		t.Fatalf("WriteViewText: %v", err)
	}
	for _, want := range []string{indirect.Next, direct.Next} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("terminal flow misses %q:\n%s", want, text.String())
		}
	}
	var out bytes.Buffer
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatalf("WriteHTML: %v", err)
	}
	indirectHTML := sourceBlock(t, out.String(), `id="`+workCardAnchor("child")+`"`, "</article>")
	if strings.Contains(indirectHTML, "Waits for you") {
		t.Errorf("indirect question is incorrectly marked as a direct owner question: %s", indirectHTML)
	}
	if got := strings.Count(indirectHTML, `href="#inbox"`); got != 1 {
		t.Errorf("indirect question has %d Inbox actions, want one: %s", got, indirectHTML)
	}
	if !strings.Contains(indirectHTML, `href="#`+workCardAnchor("parent")+`"`) {
		t.Errorf("indirect question does not link its blocking card: %s", indirectHTML)
	}
	directHTML := sourceBlock(t, out.String(), `id="`+workCardAnchor("direct")+`"`, "</article>")
	if got := strings.Count(directHTML, "Waits for you"); got != 1 {
		t.Errorf("direct question has %d wait banners, want one: %s", got, directHTML)
	}
	if got := strings.Count(directHTML, `href="#inbox"`); got != 1 {
		t.Errorf("direct question has %d Inbox actions, want one: %s", got, directHTML)
	}
}
