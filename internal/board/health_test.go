package board

import (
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
	for _, want := range []string{"Problems are not known. See the staleness notice above.", "STALE:"} {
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
	for _, want := range []string{"2 problems are for a lead to fix", "Stalled seat", "Reply overdue", "reads the thread and follows up", "status-problems", `data-view-link="teams"`} {
		if !strings.Contains(html, want) {
			t.Errorf("Health misses %q", want)
		}
	}
	quiet := Model{Config: cfg, GeneratedAt: now, PublishedAt: now.Add(-time.Minute)}
	page.Reset()
	if err := WriteHTML(&page, quiet, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"0 problems are for a lead to fix", "No sources enabled; coverage is incomplete."} {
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
