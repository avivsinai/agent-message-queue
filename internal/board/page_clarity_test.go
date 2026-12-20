package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func renderClarityPage(t *testing.T, m Model) string {
	t.Helper()
	m = withTestLabelKeyModel(m)
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	return page.String()
}

func before(haystack, needle string) int { return strings.Index(haystack, needle) }

// Defect 10: the primary card names the count, while Read details retains the exact task-list identity and home.
func TestPageClaritySourcesPutsTaskIdentityInDetails(t *testing.T) {
	t.Setenv("HOME", "/tmp/amq-owner-home")
	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
	m := Model{GeneratedAt: now, PublishedAt: now, Config: DefaultConfig()}
	home, list := "/tmp/amq-owner-home", "team-a"
	gap := UnboundClaudeListGap(testLabelKey, home, list)
	m.Sources = []SourceView{{
		Name: "claude-tasks", Status: StatusOK, Partial: true,
		unboundClaudeLists: []ClaudeUnboundList{{Home: home, List: list}},
		Coverage:           Coverage{Scope: "Claude task identity", Detail: gap},
	}}
	out := renderClarityPage(t, m)
	want := "<p>1 unbound native task list</p><details><summary>Read details</summary><p>" + gap + "</p></details>"
	if !strings.Contains(out, want) {
		t.Fatalf("source identity missing from details: %s", out)
	}
	if strings.Contains(out, "<p>"+gap+"</p><details>") {
		t.Fatal("task identity appeared outside Read details")
	}
	var regenerated strings.Builder
	if err := WriteHTML(&regenerated, withTestLabelKeyModel(m), "amq-board sync --init"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(regenerated.String(), "Regenerate in the terminal:") || !strings.Contains(regenerated.String(), "<code>amq-board sync --init</code>") {
		t.Fatal("Health lost its static Regenerate command")
	}
}

// Each row below is one observed logic defect in bead agent-message-queue-x36b.23 and the page pass of 2026-11-29.
func TestPageClarityLogic(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	usageModel := Model{Config: DefaultConfig(), GeneratedAt: now, PublishedAt: now,
		Usage: &UsageView{
			Fleet:    []Usage{{Window: usage.Window7d}},
			Accounts: []AccountUsage{{Key: "claude:/h", Harness: usage.Claude, Workers: []WorkerUsage{{Session: "s", Handle: "a", Usage: []Usage{{Window: usage.Window7d}}}}}},
		}}

	t.Run("CostOmitsEmptyTurnsAndOrdersSeatLimitsModels", func(t *testing.T) {
		// Defect 1: an empty turn box; defect 9: By model pushed actable tables below the fold.
		html := renderClarityPage(t, usageModel)
		if strings.Contains(html, "Turns a mail alert started") || strings.Contains(html, "No seat has prompt records") {
			t.Fatal("empty turn block rendered")
		}
		positions := []string{"By seat, 7 d", `id="cost-limits"`, "By model, 7 d"}
		at := -1
		for _, want := range positions {
			next := before(html, want)
			if next <= at {
				t.Fatalf("Cost order wrong near %q", want)
			}
			at = next
		}
	})

	t.Run("WaitingPromptHasOnePlainLabel", func(t *testing.T) {
		// A single producer serves both the page and check; test at the actual
		// problem boundary, not any matching class in the embedded stylesheet.
		m := healthFixture(now)
		m.Config.DialogWait = 0
		m.Stations = []Station{{Session: "s1", Handle: "held", ActivitySource: "read mail", Dialog: &SeatDialog{State: "open", What: "tool", OpenedAt: now.Add(-time.Minute)}}}
		m.Asks = nil
		probs, err := healthProblems(m, now)
		if err != nil || len(probs) != 1 || probs[0].Kind != ProblemSeatWaitsOnDialog {
			t.Fatalf("waiting-prompt problem: %v %#v", err, probs)
		}
		for _, row := range floorProblems(m, now, new(string)) {
			if row.Kind == ProblemSeatWaitsOnDialog && row.Text != "" {
				if got := problemLabel(row.Kind); got != "Waiting prompt" {
					t.Fatalf("problem label = %q, want Waiting prompt", got)
				}
			}
		}
		html := renderClarityPage(t, m)
		if !strings.Contains(html, `<span class="problem-kind">Waiting prompt</span>`) {
			t.Fatal("waiting prompt lacks its shared plain label")
		}
	})

	t.Run("StaleHealthHidesAlarmCounts", func(t *testing.T) {
		// Defect 4: one top stale statement, muted last-known plates, no alarm count beside unknown problems.
		m := healthFixture(now)
		m.PublishedAt = now.Add(-2 * time.Hour)
		m.Stale = false // The page derives the same old-publication fact the client timer uses.
		html := renderClarityPage(t, m)
		if !strings.Contains(html, `<p class="snapshot-stale is-stale" role="alert">STALE: published 2 h ago`) || !strings.Contains(html, "published 2 h ago") {
			t.Fatalf("one top stale statement missing: %s", html[before(html, `<p class="snapshot-stale`):before(html, `<p class="snapshot-stale`)+600])
		}
		if strings.Contains(html, `class="floor-counts"`) || strings.Contains(html, "1 stalled") {
			t.Fatal("alarming stale count remained")
		}
		if !strings.Contains(html, "Problems are not known. See the staleness notice above.") || strings.Contains(html, "This view is") || strings.Contains(html, "board snapshot is 2 h old") {
			t.Fatal("stale age/reason repeated")
		}
	})

	t.Run("OffStatesLastFactAndHarnessDoesNotRepeatHandle", func(t *testing.T) {
		// Defect 6: the off plate names its last activity without contradicting later unread mail.
		m := healthFixture(now)
		m.Asks, m.Stations = nil, nil
		a := RosterAgent{RosterEntry: RosterEntry{Session: "s", Handle: "agy", Harness: "agy", ValidHandle: true, Counted: true, LastReadAt: now.Add(-24 * time.Hour), PresenceSource: "polling", UnreadCount: 1, OldestUnreadAgeSeconds: (30 * time.Minute).Seconds(), EligibleCount: 1, OldestEligibleUnreadAgeSeconds: (30 * time.Minute).Seconds()}}
		st := newStation(&m, a, false, now, DefaultConfig(), now)
		m.Stations = []Station{st}
		var text strings.Builder
		writeFloor(&text, m, now, false)
		if !strings.Contains(text.String(), "No wake. Last activity: read mail 24 h ago.") || strings.Contains(text.String(), "nothing newer") {
			t.Fatalf("Off reads contradiction instead of last activity: state=%s why=%s\n+%s", st.State, st.StateWhy, text.String())
		}
	})

	t.Run("InboxFormatsAgesAndKeepsExactDatetimes", func(t *testing.T) {
		// Defect 8: relative page ages, exact machine-readable datetimes, and the configured obligation age in short form.
		between := renderClarityPageBetween(t, 24*time.Hour*14, 2*time.Hour, time.Hour)
		for _, want := range []string{"(14 d)", `datetime="2026-11-01T10:00:00Z">2 h ago`, `datetime="2026-11-01T11:00:00Z">1 h ago`} {
			if !strings.Contains(between, want) {
				t.Errorf("no %-28q in page", want)
			}
		}
	})
}

func TestPageClarityRoundTwo(t *testing.T) {
	if !strings.Contains(pageJS, `"Live, updated " + liveAge()`) || !strings.Contains(pageJS, `Date.now() - publishedAt`) {
		t.Fatal("the live age must follow the publication clock while the banner holds confirmation freshness")
	}
	detail := "3 messages with unresolved lineage; 298 ambiguous replies; 30 requests sent to other projects"
	html := renderClarityPage(t, Model{GeneratedAt: time.Now(), Sources: []SourceView{{Name: "amq", Status: StatusOK, Partial: true, ObservedAt: time.Now(), Coverage: Coverage{Detail: detail}}}})
	health := html[before(html, `<section class="view view-status"`):before(html, `<section class="view" id="rules"`)]
	if strings.Count(health, detail) != 1 {
		t.Fatalf("Health does not name the source gap exactly once: count=%d", strings.Count(health, detail))
	}
	limit := accountName(publicAccountKey(testLabelKey, "claude:/h")) + ": other sessions"
	html = renderClarityPage(t, Model{Usage: &UsageView{Fleet: []Usage{{Window: usage.Window7d}}, Accounts: []AccountUsage{{Key: "claude:/h", Harness: usage.Claude, OtherSessions: 1}}}})
	cost := html[before(html, `<section class="view view-cost"`):before(html, `<section class="view view-status"`)]
	if !strings.Contains(cost, "cost-summary") || strings.Count(cost, limit) != 1 {
		t.Fatal("Usage retains the one fleet plan disclosure next to its tables")
	}
	html = renderClarityPage(t, Model{Sources: []SourceView{{Name: "claude-tasks", Status: StatusOK, Partial: true, ObservedAt: time.Now(), Coverage: Coverage{Detail: UnboundClaudeListGap(testLabelKey, "/h/.claude", "a")}}}})
	if !strings.Contains(html, "unbound native task list") {
		t.Fatal("missing unbound list detail")
	}
}

func TestPageClaritySurfaceOmitsFaceCopyAndRequestsInbox(t *testing.T) {
	html := pageHTML
	if strings.Contains(renderClarityPage(t, Model{}), `<p class="request-headline">`) {
		t.Fatal("Requests must not repeat the Inbox navigation obligation")
	}
	flow := html[strings.Index(html, `{{define "card"}}`):strings.Index(html, `{{define "request"}}`)]
	face := flow[strings.Index(flow, "<summary>"):strings.Index(flow, "</summary>")]
	if strings.Contains(face, `<button`) {
		t.Fatal("Flow commands have their one governed copy control inside Details, not on every face")
	}
}

func renderClarityPageBetween(t *testing.T, maximum, answerAge, readAge time.Duration) string {
	t.Helper()
	question := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-3*time.Hour))
	answer := requestMessage("answer", "answer", "p2p/lead__user", reservedHuman, []string{"lead"}, "owner", requestNow.Add(-answerAge), "ask")
	answer.Body = "Take the second option"
	state := requestSnapshot(question, answer)
	state.Input.Results[0].Result.AMQ.Gates = []Gate{{Session: "s-24", OpenCount: 1, OldestAgeSeconds: maximum.Seconds()}}
	state.AnswerReceipts = map[string]AnswerReceipt{"/base#answer": {Asker: "lead", ReadAt: requestNow.Add(-readAge)}}
	cfg := DefaultConfig()
	cfg.ObligationMaxAge = "336h"
	m := state.Project(cfg, requestNow, "test")
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	return page.String()
}

func TestPageClaritySurface(t *testing.T) {
	// x36b.23 / page pass: the question ticket focuses its card's open sheet;
	// visual repetition is one CSS concern, not duplicate command markup.
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	ref, ok := Bead("demo-a1b")
	parent, parentOK := Bead("task-epic")
	if !ok || !parentOK {
		t.Fatal("invalid bead fixture")
	}
	item := Item{
		Ref: ref, Structural: true, Title: "Publish the page", State: StateActive, Owner: Owner{Kind: OwnerAgent, Handle: "claude"},
		Reason:    Reason{Field: "activation", Text: "one real reason", Since: now.Add(-time.Hour)},
		Evidence:  []Evidence{{Field: FieldSummary, Text: "the owner acts"}},
		Relations: []Relation{{Kind: RelationRelated, To: parent, Basis: "parent-child"}},
	}
	input := Input{Now: now, Config: DefaultConfig(), Known: map[string]string{"demo-a1b": "in_progress", "task-epic": "in_progress"}}
	inputs := []Item{item, {Ref: parent, Structural: true, Title: "a long parent title that is one line on the face", State: StateOpenUnowned}}
	input.Results = []NamedResult{
		{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now, Namespace: "/private/beads.db", Feeds: []Column{ColumnInFlight}, Items: inputs}},
		{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{BaseRoot: "/work/.agent-mail"}}},
	}
	model := Build(input)
	var child *Card
	for ci := range model.Columns {
		for cj := range model.Columns[ci].Cards {
			if model.Columns[ci].Cards[cj].ID == ref.String() {
				child = &model.Columns[ci].Cards[cj]
			}
		}
	}
	if child == nil {
		t.Fatal("the built fixture has no child card")
	}
	model.Flow = []StageView{{ID: child.Stage, Title: "Card", CardIDs: []string{child.ID}}}
	html := renderClarityPage(t, model)
	flow := html[before(html, `<section class="view view-flow"`):before(html, `<section class="view view-team"`)]
	shows := 0
	for _, part := range strings.Split(flow, `data-command="`)[1:] {
		command, _, _ := strings.Cut(part, `"`)
		if strings.Contains(command, `bd --readonly --sandbox show demo-a1b`) {
			shows++
		}
	}
	claims := strings.Count(flow, `update demo-a1b --claim`)
	if shows != 1 || claims != 0 {
		t.Fatalf("show commands = %d, claims = %d; want one show and no claim", shows, claims)
	}
	if strings.Count(flow, "one real reason") != 1 || strings.Count(flow, "a long parent title that is one line on the face") != 2 {
		t.Fatal("one face reason, plus one clamped face parent and its full sheet text, required")
	}
	for _, want := range []string{
		`if (target.matches(".card-sheet")) { target.open = true; }`,
		`.flow-card > .card-sheet > summary > .card-partof`,
		`-webkit-line-clamp: 1`,
		`.pr .ci`,
		`.nav-link[aria-current="page"]`,
		`.is-stale-snapshot .station`,
	} {
		if !strings.Contains(strings.Join(strings.Fields(html), ""), strings.Join(strings.Fields(want), "")) {
			t.Errorf("presentation rule missing: %s", want)
		}
	}
}
