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

// viewHTML cuts one rendered view: from its opening tag to the next view,
// so a test does not depend on the order of views.
func viewHTML(t *testing.T, html, opening string) string {
	t.Helper()
	start := strings.Index(html, opening)
	if start < 0 {
		t.Fatalf("page has no %s", opening)
	}
	view := html[start:]
	if end := strings.Index(view[1:], `<section class="view`); end >= 0 {
		view = view[:end+1]
	}
	return view
}

// Defect 10: the primary card names the count. Read details offers only the
// copied link command, not the task-list identity and home, and the identity stays in the text face.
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
	want := "<p>The board read part of this source: 1 Claude task list is not linked to this project.</p><details class=\"health-detail\"><summary>Read details</summary><p>To link the task list to this project, run the command in the project folder. <button type=\"button\" class=\"btn small copy\" data-command="
	if !strings.Contains(out, want) || !strings.Contains(out, "amq-board bind-claude-list") {
		t.Fatalf("Health lacks the plain count and the copied link command: %s", out)
	}
	if strings.Contains(out, gap) || strings.Contains(out, "Claude task identity") || strings.Contains(out, "unbound native") {
		t.Fatal("Health shows the reader's task-list words")
	}
	var regenerated strings.Builder
	if err := WriteHTML(&regenerated, withTestLabelKeyModel(m), "amq-board sync --init"); err != nil {
		t.Fatal(err)
	}
	// The command is copied, never shown.
	if !strings.Contains(regenerated.String(), `data-command="amq-board sync --init"`) || strings.Contains(regenerated.String(), "<code>amq-board sync --init</code>") {
		t.Fatal("Health lost its static Regenerate command or shows it")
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
		// The account limits sit inside the total card, as the
		// reference page has them, and By agent and By model follow side by side in one group.
		html := renderClarityPage(t, usageModel)
		if strings.Contains(html, "Turns a mail alert started") || strings.Contains(html, "No agent has prompt records") {
			t.Fatal("empty turn block rendered")
		}
		cost := viewHTML(t, html, `<section class="view view-cost"`)
		if strings.Contains(cost, "Cost by agent") || strings.Contains(cost, "Plan limits") || strings.Contains(cost, `id="cost-limits"`) {
			t.Fatal("Usage stacks a second heading or a second limits card over its groups")
		}
		// The last account limit keeps the 12px row space above the fleet disclosure line.
		if css := assetText(t, "usage.css"); !strings.Contains(css, ".usage-total > .usage-disclosure { margin-top: 12px; }") {
			t.Fatal("the fleet disclosure touches the last account limit")
		}
		positions := []string{`class="card usage-total"`, `<div class="usage-limit`, `class="usage-groups"`, "By agent, 7 d", "By model, 7 d"}
		at := -1
		for _, want := range positions {
			next := strings.Index(cost[at+1:], want)
			if next < 0 {
				t.Fatalf("Cost order wrong near %q", want)
			}
			at += 1 + next
		}
	})

	t.Run("WaitingPromptHasOnePlainLabel", func(t *testing.T) {
		// A single producer serves both the page and check; test at the actual
		// problem boundary, not any matching class in the embedded stylesheet.
		m := healthFixture(now)
		m.Config.DialogWait = 0
		m.Stations = []Station{{Session: "s1", Handle: "held", State: StationDialog, ActivitySource: "read mail", Dialog: &SeatDialog{State: "open", What: "tool", OpenedAt: now.Add(-time.Minute)}}}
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
		if !strings.Contains(html, `<b class="problem-kind">Waiting prompt</b>`) {
			t.Fatal("waiting prompt lacks its shared plain label")
		}
		// Review finding: Teams said the agent waits for the owner, and
		// Health gave its prompt to the coordinator and said that the owner
		// does not need to act.
		health := viewHTML(t, html, `<section class="view view-status"`)
		if !strings.Contains(health, `<p class="lead"><b>1 prompt</b> waits for you.`) || strings.Contains(health, "for the coordinator to fix") || strings.Contains(health, "You do not need to act") {
			t.Errorf("Health does not say that the prompt waits for the owner: %s", sourceBlock(t, health, `<p class="lead">`, `<section`))
		}
		// Beside the coordinator's problems the prompt is counted apart.
		mixed := healthFixture(now)
		mixed.Config.DialogWait = 0
		mixed.Stations = append(mixed.Stations, m.Stations...)
		health = viewHTML(t, renderClarityPage(t, mixed), `<section class="view view-status"`)
		if !strings.Contains(health, `<p class="lead"><b>1 prompt</b> waits for you. <b>2 problems</b> for the coordinator to fix.</p>`) || !strings.Contains(health, `<p class="status-row-meta health-foot">Send a nudge if the coordinator has not seen them.</p>`) {
			t.Errorf("Health does not count the prompt apart from the coordinator's problems: %s", sourceBlock(t, health, `<p class="lead">`, `<section`))
		}
		// Review finding: Teams says "waits for you" when a prompt opens, and
		// Health said "No problems found" until the prompt wait passed. Health
		// counts the prompt from the same moment, in its lead fact and in the
		// menu; the problem row still comes after the wait. With no prompt,
		// Health does not say that the owner has nothing to do.
		m.Config.DialogWait = DialogWaitDefault
		young := renderClarityPage(t, m)
		health = viewHTML(t, young, `<section class="view view-status"`)
		if rows := buildTeamHTMLViewPage(m).ListRows; len(rows) != 1 || rows[0].Groups != "you" {
			t.Errorf("fixture: Teams does not say that the agent waits for the owner: %+v", rows)
		}
		if !strings.Contains(health, `<p class="lead"><b>1 prompt</b> waits for you.</p>`) || strings.Contains(health, "problem-seat_waits_on_dialog") {
			t.Errorf("Health does not count a prompt from the moment Teams does: %s", sourceBlock(t, health, `<p class="lead">`, `<section`))
		}
		if !strings.Contains(young, `aria-label="Health, 1 needs a look"`) {
			t.Error("the menu does not count the prompt that Health names")
		}
		health = viewHTML(t, renderClarityPage(t, healthFixture(now)), `<section class="view view-status"`)
		if strings.Contains(health, "You do not need to act") || !strings.Contains(health, `<p class="status-row-meta health-foot">Send a nudge if the coordinator has not seen them.</p>`) {
			t.Errorf("Health tells the owner not to act: %s", sourceBlock(t, health, `<p class="lead">`, `<section`))
		}
	})

	t.Run("StaleHealthHidesAlarmCounts", func(t *testing.T) {
		// Defect 4: one top stale statement, muted last-known plates, no alarm count beside unknown problems.
		m := healthFixture(now)
		m.PublishedAt = now.Add(-2 * time.Hour)
		m.Stale = false // The page derives the same old-publication fact the client timer uses.
		html := renderClarityPage(t, m)
		if !strings.Contains(html, `<p class="snapshot-stale is-stale" role="alert"><span data-stale-text>This board is out of date: it was last updated 2 h ago.`) {
			t.Fatalf("one top stale statement missing: %s", html[before(html, `<p class="snapshot-stale`):before(html, `<p class="snapshot-stale`)+600])
		}
		if strings.Contains(html, `class="floor-counts"`) || strings.Contains(html, "1 stalled") {
			t.Fatal("alarming stale count remained")
		}
		if !strings.Contains(html, "Problems are not known. See the notice above.") || strings.Contains(html, "This view is") || strings.Contains(html, "board snapshot is 2 h old") {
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
		// Defect 8: relative page ages and exact machine-readable datetimes.
		// The configured age in short form left with the Mail tab; the
		// older obligations line keeps it (TestConfiguredCutoffAndCostLimitOwnership).
		between := renderClarityPageBetween(t, 24*time.Hour*14, 2*time.Hour, time.Hour)
		for _, want := range []string{`datetime="2026-11-01T10:00:00Z">2 h ago`, `datetime="2026-11-01T11:00:00Z">1 h ago`} {
			if !strings.Contains(between, want) {
				t.Errorf("no %-28q in page", want)
			}
		}
	})
}

func TestPageClarityRoundTwo(t *testing.T) {
	if !strings.Contains(pageJS, `"Live · updated " + liveAge()`) || !strings.Contains(pageJS, `Date.now() - publishedAt`) {
		t.Fatal("the live age must follow the publication clock while the banner holds confirmation freshness")
	}
	detail := "3 messages with unresolved lineage; 298 ambiguous replies; 30 requests sent to other projects"
	html := renderClarityPage(t, Model{GeneratedAt: time.Now(), Sources: []SourceView{{Name: "amq", Status: StatusOK, Partial: true, ObservedAt: time.Now(), Coverage: Coverage{Unresolved: 3 + 298, Detail: detail}}}})
	health := viewHTML(t, html, `<section class="view view-status"`)
	// Review finding: a source read in part lost its reason on Health; main
	// showed it. The plain line says once that the board read part of it,
	// and Read details give the source's words.
	if strings.Count(health, "<p>Reason: "+detail+"</p>") != 1 || strings.Count(health, "The board read part of this source.") != 1 {
		t.Fatalf("Health lacks the source's reason or does not say once that it read part of the source:\n%s", health)
	}
	// The account is named by its provider: no key, container id or path.
	limit := "Anthropic: other sessions"
	html = renderClarityPage(t, Model{Usage: &UsageView{Fleet: []Usage{{Window: usage.Window7d}}, Accounts: []AccountUsage{{Key: "claude:/h", Harness: usage.Claude, OtherSessions: 1}}}})
	cost := viewHTML(t, html, `<section class="view view-cost"`)
	if !strings.Contains(cost, `class="card usage-total"`) || strings.Count(cost, limit) != 1 || strings.Contains(cost, publicAccountKey(testLabelKey, "claude:/h")) {
		t.Fatal("Usage retains the one fleet plan disclosure next to its tables")
	}
	html = renderClarityPage(t, Model{Sources: []SourceView{{Name: "claude-tasks", Status: StatusOK, Partial: true, ObservedAt: time.Now(), Coverage: Coverage{Detail: UnboundClaudeListGap(testLabelKey, "/h/.claude", "a")}}}})
	if !strings.Contains(html, "1 Claude task list is not linked to this project") {
		t.Fatal("missing unbound list count")
	}
}

func TestPageClaritySurfaceOmitsRequestsInbox(t *testing.T) {
	if strings.Contains(renderClarityPage(t, Model{}), `<p class="request-headline">`) {
		t.Fatal("Requests must not repeat the Inbox navigation obligation")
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
	// A record fragment opens its disclosure in place;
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
	// The web board has no Work row; the text fact sheet is the card face.
	sheet := cardText(t, model, *child)
	shows := strings.Count(sheet, `bd --readonly --sandbox show demo-a1b`)
	claims := strings.Count(sheet, `update demo-a1b --claim`)
	if shows != 1 || claims != 0 {
		t.Fatalf("show commands = %d, claims = %d; want one show and no claim", shows, claims)
	}
	if strings.Count(sheet, "one real reason") != 1 || strings.Count(flowText(t, model), "a long parent title that is one line on the face") != 1 {
		t.Fatal("one face reason, plus one parent line on the flow face, required")
	}
	// The page's shared rules, read from the embedded files: no render needed.
	assets := strings.Join(strings.Fields(pageCSS+pageJS), "")
	for _, want := range []string{
		`var disclosure = target.closest("details");
      if (disclosure) { disclosure.open = true; }`,
		`.nav-item.current { background: var(--active); font-weight: 600; }`,
		`.snapshot-stale > [data-stale-text] { flex: 1 1 20rem; }`,
	} {
		if !strings.Contains(assets, strings.Join(strings.Fields(want), "")) {
			t.Errorf("presentation rule missing: %s", want)
		}
	}
}
