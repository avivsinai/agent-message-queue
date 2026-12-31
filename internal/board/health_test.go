package board

import (
	"html"
	"regexp"
	"strings"
	"testing"
	"time"
)

// healthFixture builds a model with one stalled seat and one overdue
// question, the two problems the review round used.
func healthFixture(now time.Time) Model {
	cfg := DefaultConfig()
	m := Model{Config: cfg, GeneratedAt: now, PublishedAt: now.Add(-time.Minute)}
	stalled := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "slow", ValidHandle: true, Counted: true,
		UnreadCount: 2, OldestUnreadAgeSeconds: float64((cfg.LivenessWindow + time.Hour).Seconds()), EligibleCount: 2, OldestEligibleUnreadAgeSeconds: float64((cfg.LivenessWindow + time.Hour).Seconds()),
		LastSentAt: now.Add(-7 * cfg.LivenessWindow), LastReadAt: now.Add(-8 * cfg.LivenessWindow),
		PresenceSource: "notifier_live", PresenceStatus: "active", PresenceAgeSeconds: 30,
	}}
	m.Stations = append(m.Stations, newStation(&m, stalled, false, now, cfg, now))
	m.Asks = append(m.Asks, Ask{Key: "r1", ReplyBy: now.Add(-2 * time.Hour), Kind: "question",
		Subject: "the password", Human: true, From: Participant{Handle: "owner", Session: "s0"}})
	return m
}

// x36b.15: one function feeds check, the Floor's problem rows and the
// health line's count. Two problems name the count and appear as rows with
// the check's own words.
func TestHealthLineAndFloorProblemsCountTheSameFunction(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	m := healthFixture(now)
	note := ""
	problems := floorProblems(m, now, &note)
	if len(problems) != 2 {
		t.Fatalf("want 2 problems (stalled seat, overdue question), got %d: %+v", len(problems), problems)
	}
	if line := HealthLine(m, now); line != "Fleet: 2 problems" {
		t.Errorf("health line = %q", line)
	}
	kinds := map[ProblemKind]bool{}
	for _, p := range problems {
		kinds[p.Kind] = true
	}
	if !kinds[ProblemSeatStalled] || !kinds[ProblemReplyOverdue] {
		t.Errorf("problems miss the stalled seat or the overdue reply: %+v", kinds)
	}
	clean := Model{Config: cfg, GeneratedAt: now, PublishedAt: now.Add(-time.Minute)}
	if line := HealthLine(clean, now); line != "Fleet: no problems" {
		t.Errorf("clean health line = %q", line)
	}
	one := Model{Config: cfg, GeneratedAt: now, PublishedAt: now.Add(-time.Minute)}
	one.Asks = m.Asks
	if line := HealthLine(one, now); line != "Fleet: 1 problem" {
		t.Errorf("one-problem line = %q", line)
	}
}

// A stale page claims no health anywhere: no Fleet line, never "No
// problems.", one muted not-known line on the Floor; the text view the
// same. Regression: healthProblems returned nil on a stale model and the
// template's else branch printed the quiet line from old data.
func TestStalePageClaimsNoHealth(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	m := healthFixture(now)
	m.PublishedAt = now.Add(-72 * time.Hour)
	MarkStale(&m)
	if !m.Stale {
		t.Fatal("fixture is not stale")
	}
	if line := HealthLine(m, now); line != "" {
		t.Errorf("stale model has a health line %q", line)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	if strings.Contains(html, `<p class="floor-no-problems current-only">No problems.</p>`) || strings.Contains(html, `<div class="fleet-health"`) {
		t.Error("stale page claims health in rendered markup")
	}
	for _, want := range []string{"Problems are not known. See the notice above.", "This board is out of date"} {
		if !strings.Contains(html, want) {
			t.Errorf("stale page misses the not-known line %q", want)
		}
	}
	var out strings.Builder
	if err := WriteText(&out, m); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if strings.Contains(text, "Fleet:") || strings.Contains(text, "problems:") {
		t.Errorf("stale text claims health: %q", text)
	}
	if !strings.Contains(text, "Problems are not known") {
		t.Errorf("stale text misses the not-known line: %q", text)
	}
}

// A stale model whose publication is still inside the freshness window
// never claims health either: the stale mark was decided when the model
// was built, so a nil freshness error inside the stale branch becomes a
// stale error. Regression: checkFreshness returned nil and the line said
// "Fleet: no problems" from stale data.
func TestStaleInsideWindowClaimsNoHealth(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	m := healthFixture(now)
	m.PublishedAt = now.Add(-time.Minute)
	// The reviewer's case: the model carries stale=true (decided when it
	// was built) while the publication is still inside the window, so
	// MarkStale would clear it; the faces must not consult it.
	m.Stale = true
	if line := HealthLine(m, now); line != "" {
		t.Errorf("stale-inside-window model has a health line %q", line)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	if strings.Contains(html, "Fleet: no problems") {
		t.Error("stale-inside-window page claims health")
	}
	if !strings.Contains(html, "Problems are not known") {
		t.Error("stale-inside-window page misses the not-known line")
	}
}

// A refused check on a fresh model is also not known, on every face.
func TestRefusedCheckClaimsNotKnown(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	m := healthFixture(now)
	m.PublishedAt = time.Time{} // checkFreshness refuses a zero publication
	var page strings.Builder
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	if strings.Contains(html, `<p class="floor-no-problems current-only">No problems.</p>`) {
		t.Error("refused check prints the quiet line")
	}
	if !strings.Contains(html, "Problems are not known") {
		t.Error("refused check misses the not-known line")
	}
}

// The page renders the health line in the masthead, the problem rows on the
// Floor with a seat link, and one folded disclosure; without problems the
// quiet line says so.
func TestHTMLPageCarriesHealthAndProblemRows(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	m := healthFixture(now)
	var page strings.Builder
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	for _, want := range []string{`<p class="lead"><b>2 problems</b> for the coordinator to fix.</p>`, "Stalled agent", "Reply overdue", "reads the thread and follows up", "status-problems", `data-view-link="teams"`} {
		if !strings.Contains(html, want) {
			t.Errorf("Health misses %q", want)
		}
	}
	quiet := Model{Config: cfg, GeneratedAt: now, PublishedAt: now.Add(-time.Minute)}
	page.Reset()
	if err := WriteHTML(&page, quiet, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<p class="lead"><b>No problems found. No source is turned on, so the board checked nothing.</b></p>`} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("quiet Health misses %q", want)
		}
	}
}

// The Floor of the text view carries the same three rows: problems, the
// quiet line, and the not-known line; never "No problems." on stale data.
func TestTextFloorRowsMatchThePage(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	with := healthFixture(now)
	var out strings.Builder
	if err := WriteText(&out, with); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "problems:\n    Stalled seat:") {
		t.Errorf("text floor misses the problem rows: %q", out.String())
	}
	clean := Model{Config: with.Config, GeneratedAt: now, PublishedAt: now.Add(-time.Minute)}
	out.Reset()
	if err := WriteText(&out, clean); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "problems:") {
		t.Error("clean text floor prints problem rows")
	}
	stale := healthFixture(now)
	stale.PublishedAt = now.Add(-72 * time.Hour)
	MarkStale(&stale)
	out.Reset()
	if err := WriteText(&out, stale); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "No problems.") {
		t.Error("stale text floor prints the quiet line")
	}
	if !strings.Contains(out.String(), "Problems are not known") {
		t.Error("stale text floor misses the not-known line")
	}
}

// The text view's Floor section lists the problem rows first, from the same
// function, and the header carries the health line.
func TestTextCarriesHealthAndProblemRows(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	m := healthFixture(now)
	var out strings.Builder
	if err := WriteText(&out, m); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "Fleet: 2 problems") {
		t.Errorf("text header misses the health line: %q", text)
	}
	if !strings.Contains(text, "problems:\n    Stalled seat:") {
		t.Errorf("floor section misses the problem rows: %q", text)
	}
}

// healthVisibleText is the Health view's text with tags, attributes,
// scripts and styles removed. Closed disclosures count: a reader can open them.
func healthVisibleText(t *testing.T, page string) string {
	t.Helper()
	view := viewHTML(t, page, `<section class="view view-status"`)
	view = regexp.MustCompile(`(?s)<(script|style)\b.*?</(script|style)>`).ReplaceAllString(view, " ")
	return html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(view, " "))
}

// Health names every source in plain words, shows
// readable times only, keeps the version inside Snapshot details, and says
// each state in the same words as its note. The model comes from Build, the
// production builder, with the sources a real board reads and a reload
// failure added the way serve adds it.
// Regression: the page showed "amq-history", "board-state",
// "2026-12-23T02:17:49Z", "AMQ board dev", "degraded, partial" next to
// "could not read", "No check rule fired; coverage is incomplete." and
// "seats a new message wakes".
func TestHealthShowsPlainNamesAndReadableTimes(t *testing.T) {
	now := time.Date(2026, 12, 23, 2, 17, 49, 0, time.UTC)
	const version = "v0.0.0-health.7"
	m := Build(Input{Config: DefaultConfig(), Now: now, Version: version, Results: []NamedResult{
		{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now.Add(-20 * time.Second)}},
		{Name: "amq-history", Result: Result{Status: StatusDegraded, ReadFailed: true, ObservedAt: now.Add(-3 * time.Minute), Detail: "history publication failed", Coverage: Coverage{Unresolved: 1, Detail: "history publication failed"}}},
		{Name: "claude-tasks", Result: Result{Status: StatusOK, ObservedAt: now.Add(-time.Minute), Coverage: Coverage{Skipped: 2, Detail: "two lists skipped"}}},
		{Name: "codex-goals", Result: Result{Status: StatusUnavailable, HomeAbsent: true, ObservedAt: now.Add(-time.Minute)}},
		{Name: "board-watcher", Result: Result{Status: StatusDegraded, ObservedAt: now.Add(-time.Minute), Detail: "repeated full passes"}},
		{Name: "ext:linear-issues", Result: Result{Status: StatusOK, ObservedAt: now.Add(-time.Minute)}},
	}})
	m.Sources = append(m.Sources, SourceView{Name: "board-state", Status: StatusDegraded, Partial: true, Detail: "Published snapshot could not be reloaded"})
	m.PublishedAt, m.ConfirmedAt, m.Generation = now.Add(-2*time.Minute), now.Add(-time.Minute), 1
	// The delivery row needs an agent: with none the page leaves the row out.
	m.Stations = []Station{{Session: "s1", Handle: "coder"}}
	page := renderClarityPage(t, m)
	text := healthVisibleText(t, page)
	for _, key := range []string{"amq-history", "board-state", "board-watcher", "claude-tasks", "codex-goals", "ext:", "linear-issues"} {
		if strings.Contains(text, key) {
			t.Errorf("Health shows the source key %q:\n%s", key, text)
		}
	}
	if stamp := regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}`).FindString(text); stamp != "" {
		t.Errorf("Health shows the ISO time stamp %q:\n%s", stamp, text)
	}
	for _, want := range []string{"Message history could not be read, 3 min ago", "Checked " + clockWords(now.Add(-3*time.Minute)) + ".",
		"Message history", "Board snapshot", "File watcher", "Linear issues", "Claude tasks", "Codex goals",
		"Published 2 min ago, last checked 1 min ago", "Agents that get a message when one arrives", clockWords(m.PublishedAt)} {
		if !strings.Contains(text, want) {
			t.Errorf("Health lacks %q:\n%s", want, text)
		}
	}
	// The version is only inside Snapshot details.
	details := regexp.MustCompile(`(?s)<details class="note health-note"><summary>Snapshot details</summary>.*?</details>`)
	view := viewHTML(t, page, `<section class="view view-status"`)
	if !strings.Contains(details.FindString(view), version) {
		t.Errorf("Snapshot details lack the version %q", version)
	}
	if outside := healthVisibleText(t, details.ReplaceAllString(view, "")); strings.Contains(outside, version) || strings.Contains(outside, "AMQ board v") {
		t.Errorf("Health shows the version outside Snapshot details:\n%s", outside)
	}
	for _, jargon := range []string{"No check rule fired", "coverage is incomplete", "seats a new message wakes", "no recent seats", ", partial", "degraded", "STALE", "not present"} {
		if strings.Contains(text, jargon) {
			t.Errorf("Health shows the jargon %q:\n%s", jargon, text)
		}
	}
	// Each source row's state says what its note says.
	rows := statusViewPage(nil, m).(statusPage).Sources
	if len(rows) != len(m.Sources) {
		t.Fatalf("Sources rows = %d, want %d", len(rows), len(m.Sources))
	}
	for _, row := range rows {
		want := map[string]string{"The board could not read this source.": "Failed", "Read in full.": "Read", "The board read part of this source.": "Partly read", "Not set up. Nothing failed.": "Not set up", "The board has not read this source recently.": "Out of date"}[row.Note]
		if want == "" || row.State != want {
			t.Errorf("%s: state %q does not match note %q", row.Name, row.State, row.Note)
		}
	}
}

// Health names a mailbox whose messages AMQ set aside, with a Copy button
// for the read-only list, and a mailbox name AMQ does not accept. Both are
// plain words: no command, flag or path shows on the page.
func TestHealthNamesSetAsideMessagesAndUnusableMailboxes(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	amq := Result{
		Status: StatusOK, ObservedAt: now,
		AMQ: &AMQContext{BaseRoot: root, Sessions: []SessionInfo{{Name: "alpha", Path: root + "/alpha"}}},
		Roster: []RosterEntry{
			{Session: "alpha", Handle: "coder", ValidHandle: true, Counted: true, DLQCount: 2},
			{Session: "alpha", Handle: "Bad Name", ValidHandle: false, Counted: true},
			{Session: "alpha", Handle: "quiet", ValidHandle: true, Counted: true},
		},
	}
	m := Build(Input{Results: []NamedResult{{Name: "amq", Result: amq}}, Config: DefaultConfig(), Now: now})
	// The published snapshot adds its base root after Build.
	m.BaseRoot = root
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	view := viewHTML(t, withoutEmbeddedAssets(out.String()), `<section class="view view-status"`)
	for _, want := range []string{
		`<span class="status-machine-what">Messages set aside: coder<span class="status-machine-detail">2 messages to coder in alpha could not be read, so AMQ set them aside. To see them, run the command in the project folder. <button type="button" class="btn small copy" data-command="`,
		`data-project-folder aria-label="Copy command: list set-aside messages">Copy command</button></span></span><span class="status-machine-state bad">set aside</span>`,
		`<span class="status-machine-what">Unusable mailbox: Bad Name<span class="status-machine-detail">AMQ does not accept this mailbox name in alpha, so no message reaches it.</span></span><span class="status-machine-state bad">unusable</span>`,
	} {
		if !strings.Contains(view, want) {
			t.Errorf("Health lacks %s:\n%s", want, view)
		}
	}
	if !strings.Contains(view, "amq dlq list --me coder") || strings.Contains(view, "Messages set aside: quiet") || strings.Contains(view, "Unusable mailbox: quiet") {
		t.Fatalf("Health copies the wrong list or names a healthy mailbox:\n%s", view)
	}
	visible := html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(view, " "))
	if strings.Contains(visible, "amq dlq") || strings.Contains(visible, root) || strings.Contains(visible, "--me") {
		t.Fatalf("Health shows a command or a path:\n%s", visible)
	}
}
