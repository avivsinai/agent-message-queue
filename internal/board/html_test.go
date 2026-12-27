package board

import (
	"encoding/json"
	"html"
	"io/fs"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Design 9.1 and slice 6 (finding 15): source text reaches the page only
// escaped, the embedded page model parses back equal, the page script builds no
// markup from strings, and a hostile handle yields no command.
func TestHTMLEscapesHostileTextAndRoundTripsTheModel(t *testing.T) {
	const hostile = `"><img src=x onerror=alert(1)>';touch /tmp/x;'</script><!--` + "\u2028"
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	bead, _ := Bead("demo-a1b")
	obligation, _ := Obligation("s1/alpha/demo")
	agent := Owner{Kind: OwnerAgent, Handle: hostile, Session: hostile, Display: hostile}
	amq := Result{
		Status: StatusDegraded, Detail: hostile, ObservedAt: now,
		Coverage: Coverage{Window: hostile, Detail: hostile + " gap"},
		Feeds:    []Column{ColumnWaiting, ColumnBlocked},
		AMQ: &AMQContext{
			Project: hostile, Peers: []string{hostile},
			Sessions: []SessionInfo{{Name: hostile, Path: hostile}},
			Gates:    []Gate{{Session: hostile, OpenCount: 1}},
		},
		Roster: []RosterEntry{{Session: hostile, Handle: hostile, PresenceSource: "notifier_live", CountError: hostile}},
		Items: []Item{{
			Ref: obligation, Title: hostile, State: StateNeedsHuman, Structural: true,
			Owner:     Owner{Kind: OwnerHuman, Handle: "user"},
			Requester: &agent, WaitsOn: []Owner{agent},
			Reason: Reason{Field: hostile, Text: hostile, Since: now.Add(-time.Hour)},
			Evidence: []Evidence{
				{Field: hostile, Value: hostile, Text: hostile, At: now, URL: "javascript:alert(1)"},
				{Field: hostile, Value: hostile, At: now, URL: "https://forge.example.net/o/r/pull/1"},
			},
			Obligation: &ObligationFacts{
				OpenerID: hostile, Thread: hostile, OwnerSession: hostile,
				Destination:    &Destination{Handle: hostile, Session: hostile, Project: hostile},
				CompletionKind: "answer", AcknowledgeKind: "status",
			},
		}},
	}
	beads := Result{Status: StatusOK, ObservedAt: now, Items: []Item{{
		Ref: bead, Title: hostile, State: StateActive, Structural: true, Owner: agent,
		Reason:    Reason{Field: hostile, Text: hostile, Since: now.Add(-48 * time.Hour)},
		Relations: []Relation{{Kind: RelationRelated, To: bead, Basis: hostile}},
		Evidence:  []Evidence{{Field: hostile, Value: hostile, Text: hostile, At: now}},
	}}}
	m := Build(Input{
		Results: []NamedResult{{Name: "amq", Result: amq}, {Name: "beads", Result: beads}, {Name: hostile, Result: Result{Status: StatusUnavailable, Detail: hostile}}},
		Known:   map[string]string{"demo-a1b": "in_progress"},
		Config:  DefaultConfig(), Now: now, Version: hostile, Dir: hostile,
	})
	cost := 1.5
	m.Usage = &UsageView{
		Fleet: []Usage{{Window: hostile, Unknown: hostile}},
		Accounts: []AccountUsage{{Key: hostile, Harness: hostile, Detail: hostile, OtherSessions: 1,
			Limits: []usage.Limit{{Kind: "unknown", Name: hostile, Reason: hostile}},
			Other:  []Usage{{Window: hostile, CostUSD: &cost, CostKind: hostile}}}},
	}

	var page strings.Builder
	if err := WriteHTML(&page, m, Quote([]string{"amq-board", "--html", "--out", hostile})); err != nil {
		t.Fatal(err)
	}
	html := page.String()

	// Finish review of this page: a source both degraded and partial named
	// only its error in the empty state and dropped its coverage gap.
	for _, c := range m.Columns {
		if c.ID == ColumnBlocked && !strings.Contains(c.Empty, hostile+" gap") {
			t.Errorf("empty column hides the coverage gap: %q", c.Empty)
		}
	}

	const open = `<script type="application/json" id="model">`
	start := strings.Index(html, open)
	end := strings.Index(html[start:], "</script>")
	if start < 0 || end < 0 {
		t.Fatal("no embedded model")
	}
	embedded := html[start+len(open) : start+end]
	var got, want any
	if err := json.Unmarshal([]byte(embedded), &got); err != nil {
		t.Fatalf("embedded model does not parse: %v", err)
	}
	raw, _ := json.Marshal(buildPageModel(m))
	_ = json.Unmarshal(raw, &want)
	if !reflect.DeepEqual(got, want) {
		t.Fatal("embedded model differs from the page model")
	}

	outside := html[:start] + html[start+end:]
	for _, bad := range []string{"<img", "onerror=alert(1)>", "</script><!--", "<!--", "\u2028"} {
		if strings.Contains(outside, bad) || strings.Contains(embedded, bad) {
			t.Errorf("page holds %q unescaped", bad)
		}
	}
	if strings.Contains(outside, "javascript:") {
		t.Error("page links a non-https URL")
	}
	// PR #1209 review: an https URL on a host that is not a configured forge
	// became a link; it must stay text.
	if strings.Contains(outside, `href="https://forge.example.net`) {
		t.Error("page links an https URL outside the configured forge hosts")
	}
	if !strings.Contains(outside, "&#34;&gt;&lt;img src=x onerror=alert(1)&gt;") {
		t.Error("hostile text is not rendered escaped")
	}
	for _, c := range m.Columns {
		for _, card := range c.Cards {
			for _, a := range card.Actions {
				if strings.Contains(a.Command, "img src") || strings.Contains(a.Command, "touch") {
					t.Errorf("command built from a hostile value: %s", a.Command)
				}
			}
		}
	}
	for _, rs := range m.Roster {
		for _, a := range append(rs.Agents, rs.Quiet...) {
			if a.Action != nil {
				t.Errorf("hostile handle got a command: %s", a.Action.Command)
			}
		}
	}
	if strings.Contains(outside, "--to &#39;&#34;&gt;&lt;img") || strings.Contains(outside, "--to &#39;\"&gt;") {
		t.Error("page offers a command for a hostile handle")
	}
}

// Live board, 2026-10-25: a missing age repeated its label. Every rendering
// of the row reads the missing age once.
func TestHTMLUnknownStateAgeReadsOnce(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	ref, _ := Obligation("s1/alpha/demo")
	alpha := Owner{Kind: OwnerAgent, Handle: "alpha", Session: "s1"}
	amq := Result{Status: StatusOK, ObservedAt: now, Feeds: []Column{ColumnWaiting}, Items: []Item{{
		Ref: ref, Title: "Pick the retry window", State: StateNeedsHuman, Structural: true,
		Owner: Owner{Kind: OwnerHuman, Handle: "user"}, Requester: &alpha, WaitsOn: []Owner{alpha},
		Reason: Reason{Field: "kind", Text: "todo owed by user"},
	}}}
	m := Build(Input{Results: []NamedResult{{Name: "amq", Result: amq}}, Config: DefaultConfig(), Now: now})
	// Live board: the header must retain publication age when a view is rendered later.
	m.PublishedAt = now.Add(-time.Hour)
	var page strings.Builder
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	if html := page.String(); strings.Contains(html, "Requested Requested") || strings.Contains(html, "unknown unknown") {
		t.Error(`a missing age must not repeat its label in one rendering`)
	}
	if !strings.Contains(page.String(), `datetime="2026-10-25T11:00:00Z"`) {
		t.Error("snapshot timestamp became the later view-render time")
	}
}

// A card face shows its one-sentence summary, and a conventional-commit
// prefix becomes a chip so the title starts with its noun.
func TestHTMLCardShowsSummaryAndPrefixChip(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	bead, _ := Bead("demo-a1b")
	beads := Result{Status: StatusOK, ObservedAt: now, Items: []Item{{
		Ref: bead, Title: "fix(board): coverage notes name real gaps", State: StateBlocked, Structural: true,
		Owner:  Owner{Kind: OwnerAgent, Handle: "alpha", Display: "alpha"},
		Reason: Reason{Field: "status", Text: "bead blocked", Since: now.Add(-time.Hour)},
	}}}
	m := Build(Input{Results: []NamedResult{{Name: "beads", Result: beads}}, Config: DefaultConfig(), Now: now})
	// Build places the card in a column; Flow stages come from projection,
	// so the card is staged here as Project would.
	for i := range m.Columns {
		for j := range m.Columns[i].Cards {
			c := &m.Columns[i].Cards[j]
			c.Summary, c.Stage = "Coverage notes name only the sources that missed records.", StageBlocked
			m.Flow = append(m.Flow, StageView{ID: StageBlocked, Title: StageBlocked.Title(), CardIDs: []string{c.ID}})
		}
	}
	// The web board has no Work page; the flow text view is the card face.
	// It shows the summary and not a reason that only restates the state.
	text := flowText(t, m)
	if !strings.Contains(text, "      Coverage notes name only the sources that missed records.\n") {
		t.Error("the Flow card does not show its summary")
	}
	if strings.Contains(text, "bead blocked") {
		t.Error("the Flow card restates its state instead of showing its summary")
	}
	// The Inbox row is the web face that keeps the prefix chip.
	m.Inbox.Items = []OwnerItem{{ID: "ask-1", Kind: "question", Title: "fix(board): coverage notes name real gaps", Since: now}}
	var page strings.Builder
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), `<span class="cc">fix(board)</span> Coverage notes name real gaps`) {
		t.Error("the title prefix is not a chip before the title")
	}
}

// Health names each source the board did not read in full. A source row
// offers a step the board detects (a command the owner copies but never
// sees), says "Nothing for you to do" only when it knows no step exists, and
// otherwise says neither.
func TestHealthSourceRowsOfferOwnerSteps(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	bindCommand := func(home, list string) string {
		homeRef := publicClaudeBindingRef(testLabelKey, claudeHomeRefSource, home)
		return projectCommand("", "", "", []string{"amq-board", "bind-claude-list", "--home", homeRef, "--list", claudeBindingRef(claudeTasksSource, list)})
	}
	const nothing = "<p>Nothing for you to do.</p>"
	rows := []struct {
		name          string
		result        Result
		command, want string
	}{
		{"beads", Result{Status: StatusOK, Coverage: Coverage{Unresolved: 238, Detail: "238 mentioned bead ids over the lookup cap"}}, "", nothing},
		{"claude-tasks", Result{Status: StatusOK, UnboundClaudeLists: []ClaudeUnboundList{{Home: "/h/.claude", List: "team-a"}}, Coverage: Coverage{Unresolved: 1, Detail: UnboundClaudeListGap(testLabelKey, "/h/.claude", "team-a")}},
			bindCommand("/h/.claude", "team-a"), ""},
		// Opaque fields keep a home containing the old text separator from
		// corrupting the copy-ready command.
		{"claude-tasks", Result{Status: StatusOK, UnboundClaudeLists: []ClaudeUnboundList{{Home: "/h in alias", List: "team-a"}}, Coverage: Coverage{Unresolved: 1, Detail: UnboundClaudeListGap(testLabelKey, "/h in alias", "team-a")}},
			bindCommand("/h in alias", "team-a"), ""},
		{"codex-goals", Result{Status: StatusUnavailable, Detail: SQLite3Missing}, "", "<p>Install sqlite3.</p>"},
		{"github", Result{Status: StatusDegraded, Detail: "gh api graphql failed: HTTP 401"}, "", ""},
	}
	for _, row := range rows {
		row.result.ObservedAt = now
		m := Build(Input{Results: []NamedResult{{Name: row.name, Result: row.result}}, Config: DefaultConfig(), Now: now})
		m.Config.Pages = []string{"status"}
		sources, _, _ := strings.Cut(viewHTML(t, renderClarityPage(t, m), `<table class="status-table health-sources">`), "</table>")
		if hasCopy := strings.Contains(sources, "Copy command"); hasCopy != (row.command != "") {
			t.Errorf("%s: copy step shown = %v, want %v", row.name, hasCopy, row.command != "")
		}
		if row.command != "" && (!strings.Contains(sources, `data-command="`+html.EscapeString(row.command)+`"`) || strings.Contains(sources, ">"+html.EscapeString(row.command)+"<")) {
			t.Errorf("%s: the row does not copy, or shows, %s", row.name, row.command)
		}
		if row.want != "" && !strings.Contains(sources, row.want) {
			t.Errorf("%s: the Health source row lacks %s", row.name, row.want)
		}
		if row.want != nothing && strings.Contains(sources, nothing) {
			t.Errorf("%s: says there is nothing to do while the board cannot know", row.name)
		}
	}
}

// The Agents view lists sessions with a live wake or recent presence first
func TestHTMLInboxDecisionCopiesOneAnswerPerOption(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	answer := func(label, body string) Action {
		return newAction(label, "amq", "send", "--me", "user", "--to", "demo-lead", "--kind", "answer", "--body", body)
	}
	m := Model{GeneratedAt: now, Inbox: Inbox{Items: []OwnerItem{{
		ID: "demo/q1", Kind: "question", Title: "Pick a store", From: "demo-lead in demo", Since: now.Add(-time.Hour), Blocking: true,
		Options:     []OwnerOption{{Label: "Files", Pros: []string{"No dependency"}}, {Label: "Log", Cons: []string{"Needs a lock"}}},
		Recommended: "Log",
		Answer:      []Action{answer("answer Files", "Files"), answer("answer Log", "Log"), answer("complete: answer demo-lead", "-")},
	}}}}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	for _, want := range []string{
		`aria-label="Inbox, 1 waiting"`,
		// The card carries the blocking mark; the page has no count headline.
		`<span class="mark mark-flag" aria-hidden="true"></span>Blocks work</span>`,
		`<span class="option-head">B · Log <span class="recommended">recommended</span></span>`,
		`<span class="pros-cons-item">No dependency</span>`, `<span class="pros-cons-item">Needs a lock</span>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("Inbox view lacks %q", want)
		}
	}
	log, files, free := strings.Index(html, ">Copy answer: Log</button>"), strings.Index(html, ">Copy answer: Files</button>"), strings.Index(html, ">Copy free answer</button>")
	if log < 0 || files < 0 || free < 0 || log > files || files > free {
		t.Errorf("answer buttons missing or out of order: Log %d, Files %d, free %d", log, files, free)
	}
}

// The Cost view lists each model row with its cost and share, in the order
// the usage view gives them.
func TestHTMLCostListsEachModelWithCostAndShare(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	cost := func(v float64) *float64 { return &v }
	window := func(w string, c float64) Usage {
		return Usage{Window: w, Fresh: 1000, CostUSD: cost(c), CostKind: usage.ListPrice}
	}
	m := Model{GeneratedAt: now, Usage: &UsageView{
		Fleet: []Usage{window("5h", 4), window("7d", 300)},
		FleetModels: []ModelUsage{
			{Model: "demo-large", Harness: "claude", Usage: []Usage{window("5h", 3), window("7d", 225)}},
			{Model: "demo-small", Harness: "codex", Usage: []Usage{window("5h", 1), window("7d", 75)}},
		},
	}}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	if !strings.Contains(html, "List-price equivalent: $4.00 in the last 5 h, $300.00 in 7 d.") {
		t.Error("Cost view lacks the fleet sentence")
	}
	large, small := strings.Index(html, `data-usage-model>
        <div>
          <div class="usage-row-label">demo-large</div>`), strings.Index(html, `data-usage-model>
        <div>
          <div class="usage-row-label">demo-small</div>`)
	if large < 0 || small < 0 || large > small {
		t.Errorf("model rows missing or out of the usage view's order: large %d, small %d", large, small)
	}
	if !strings.Contains(html, "$225.00") || !strings.Contains(html, "75.0%") || !strings.Contains(html, "25.0%") {
		t.Error("model rows lack their cost or share")
	}
	// Each model row draws its share as a bar of that width.
	for _, bar := range []string{`<rect class="usage-fill" width="75.0%"`, `<rect class="usage-fill" width="25.0%"`} {
		if !strings.Contains(html, bar) {
			t.Errorf("model rows lack the share bar %q", bar)
		}
	}
}

func TestHTMLCostEmptyUsageNote(t *testing.T) {
	const sentence = "No token usage is recorded in this snapshot."
	usageView := func() *UsageView {
		seven := Usage{Window: usage.Window7d, In: 15_000, CacheRead: 70_000, CacheWrite: 6_500, Out: 3_000, Fresh: 24_500}
		return &UsageView{
			Fleet:       []Usage{seven},
			FleetModels: []ModelUsage{{Model: "claude-sonnet-4-6", Harness: usage.Claude, Usage: []Usage{seven}}},
		}
	}
	for _, test := range []struct {
		name  string
		model func(t *testing.T) Model
		note  string
		want  int
	}{
		{
			name: "30 d window with 7 d usage",
			// Review finding: PR #2837 review item 2: an unsupported window must not claim that the board has no usage.
			model: func(t *testing.T) Model {
				m, _ := machineHistoryFixtureModel(t)
				m.Usage = usageView()
				return WithMachineHistoryWindow(m, "30d")
			},
			want: 0,
		},
		{
			name: "30 d window without project history",
			// Review finding: PR #2837 review item 2: an unsupported window must not claim that the board has no usage.
			model: func(t *testing.T) Model {
				m := WithMachineHistoryStatus(Model{GeneratedAt: time.Now(), UsageState: "ready", Usage: usageView()}, false, false)
				return WithMachineHistoryWindow(m, "30d")
			},
			want: 0,
		},
		{
			name: "project history without usage",
			// Review finding: PR #2837 review item 9: project history keeps one plain empty-usage explanation.
			model: func(t *testing.T) Model {
				return WithMachineHistoryStatus(Model{GeneratedAt: time.Now(), UsageState: "ready"}, true, false)
			},
			note: `<p class="note">No token usage is recorded in this snapshot.</p>`,
			want: 1,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var page strings.Builder
			if err := WriteHTML(&page, test.model(t), ""); err != nil {
				t.Fatal(err)
			}
			note := test.note
			if note == "" {
				note = sentence
			}
			if got := strings.Count(page.String(), note); got != test.want {
				t.Fatalf("empty-usage sentence count = %d, want %d", got, test.want)
			}
		})
	}
}

// Every style and script file under web/ is listed in pageAssets, and every
// listed name has a file, so a page's files cannot be left out of the page
// or listed without being there.
func TestPageAssetsListEveryWebFile(t *testing.T) {
	files, err := fs.Glob(webAssets, "web/*")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, file := range files {
		name := strings.TrimSuffix(strings.TrimSuffix(path.Base(file), ".css"), ".js")
		if !slices.Contains(pageAssets, name) {
			t.Errorf("%s is embedded but not listed in pageAssets", file)
		}
		found[name] = true
	}
	for _, name := range pageAssets {
		if !found[name] {
			t.Errorf("pageAssets lists %s, which has no web/%s.css or web/%s.js", name, name, name)
		}
	}
}

// assetText returns one embedded page file, such as "team.css".
func assetText(t *testing.T, name string) string {
	t.Helper()
	data, err := webAssets.ReadFile("web/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The page ships no task catalogue: no page has a task-attach field, and the
// page must not grow with history. The catalogue stays in --json and
// model.json only.
func TestPageShipsNoTaskCatalogue(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	bead, _ := Bead("demo-c7d")
	alias := "beads:/work/.beads:demo-c7d"
	fact := Item{Ref: bead, Source: "beads", Title: "Catalogue only task title", State: StateActive, Structural: true, Owner: Owner{Kind: OwnerAgent, Handle: "worker"}}
	s := Snapshot{
		Generation: 1, PublishedAt: now, labelKey: testLabelKey,
		Input:    Input{Dir: "/work", Known: map[string]string{"demo-c7d": "in_progress"}, Results: []NamedResult{{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now}}}},
		Tasks:    map[string]Task{"task-1": {ID: "task-1", Title: "Catalogue only task title", Authority: alias, Aliases: []string{alias}}},
		Facts:    map[string]AliasFact{alias: {Alias: alias, Fact: fact, ObservedAt: now}},
		Messages: map[string]Message{},
	}
	m := s.Project(DefaultConfig(), now, "test")
	if len(m.Catalogue) == 0 {
		t.Fatal("fixture has no task catalogue to leave out")
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	const open = `<script type="application/json" id="model">`
	start := strings.Index(html, open)
	if start < 0 {
		t.Fatal("no embedded model")
	}
	embedded := html[start+len(open) : start+strings.Index(html[start:], "</script>")]
	for _, unwanted := range []string{`"catalogue"`, `"redirects"`, "Catalogue only task title", "demo-c7d"} {
		if strings.Contains(embedded, unwanted) {
			t.Errorf("embedded page model carries %q: %s", unwanted, embedded)
		}
	}
	if strings.Contains(html, `id="board-tasks"`) || strings.Contains(html, "<datalist") {
		t.Error("page ships the task-attach list")
	}
}
