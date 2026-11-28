package board

import (
	"strings"
	"testing"
	"time"
)

// x36b.15: one function feeds check, the Floor's problem rows and the
// health line's count. Two problems name the count and appear as rows with
// the check's own words.
func TestHealthLineAndFloorProblemsCountTheSameFunction(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	m := Model{Config: cfg, GeneratedAt: now, PublishedAt: now.Add(-time.Minute)}
	stalled := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "slow", ValidHandle: true, Counted: true,
		UnreadCount: 2, OldestUnreadAgeSeconds: float64((cfg.LivenessWindow + time.Hour).Seconds()),
		LastSentAt: now.Add(-7 * cfg.LivenessWindow), LastReadAt: now.Add(-8 * cfg.LivenessWindow),
		PresenceSource: "notifier_live", PresenceStatus: "active", PresenceAgeSeconds: 30,
	}}
	m.Stations = append(m.Stations, newStation(&m, stalled, false, now, cfg, now))
	m.Asks = append(m.Asks, Ask{Key: "r1", ReplyBy: now.Add(-2 * time.Hour), Kind: "question",
		Subject: "the password", Human: true, From: Participant{Handle: "owner", Session: "s0"}})
	problems := floorProblems(m, now)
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

// A stale snapshot claims no health: no line on the page, none in the text
// header; the stale alert keeps that job.
func TestStaleSnapshotClaimsNoHealth(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	m := Model{Config: DefaultConfig(), GeneratedAt: now, PublishedAt: now.Add(-72 * time.Hour)}
	MarkStale(&m)
	if !m.Stale {
		t.Fatal("fixture is not stale")
	}
	if line := HealthLine(m, now); line != "" {
		t.Errorf("stale model has a health line %q", line)
	}
	var out strings.Builder
	if err := WriteText(&out, m); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "Fleet:") {
		t.Errorf("stale text header claims health: %q", out.String())
	}
}

// The page renders the health line in the masthead, the problem rows on the
// Floor with a seat link, and one folded disclosure; without problems the
// quiet line says so.
func TestHTMLPageCarriesHealthAndProblemRows(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	m := Model{Config: cfg, GeneratedAt: now, PublishedAt: now.Add(-time.Minute)}
	stalled := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "slow", ValidHandle: true, Counted: true,
		UnreadCount: 2, OldestUnreadAgeSeconds: float64((cfg.LivenessWindow + time.Hour).Seconds()),
		LastSentAt: now.Add(-7 * cfg.LivenessWindow), LastReadAt: now.Add(-8 * cfg.LivenessWindow),
		PresenceSource: "notifier_live", PresenceStatus: "active", PresenceAgeSeconds: 30,
	}}
	m.Stations = append(m.Stations, newStation(&m, stalled, false, now, cfg, now))
	m.Asks = append(m.Asks, Ask{Key: "r1", ReplyBy: now.Add(-2 * time.Hour), Kind: "question",
		Subject: "the password", Human: true, From: Participant{Handle: "owner", Session: "s0"}})
	var page strings.Builder
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	for _, want := range []string{"Fleet: 2 problems", "Stalled seat", "Reply overdue",
		"takes the default", "Coverage, rules and quiet mailboxes", "floor-problems"} {
		if !strings.Contains(html, want) {
			t.Errorf("page misses %q", want)
		}
	}
	if !strings.Contains(html, "#station-") {
		t.Error("a seat problem does not link to its plate")
	}
	quiet := Model{Config: cfg, GeneratedAt: now, PublishedAt: now.Add(-time.Minute)}
	page.Reset()
	if err := WriteHTML(&page, quiet, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), "Fleet: no problems") {
		t.Errorf("quiet page misses the health line: %s", html[:200])
	}
}

// The text view's Floor section lists the problem rows first, from the same
// function, and the header carries the health line.
func TestTextCarriesHealthAndProblemRows(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	m := Model{Config: cfg, GeneratedAt: now, PublishedAt: now.Add(-time.Minute)}
	stalled := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "slow", ValidHandle: true, Counted: true,
		UnreadCount: 2, OldestUnreadAgeSeconds: float64((cfg.LivenessWindow + time.Hour).Seconds()),
		LastSentAt: now.Add(-7 * cfg.LivenessWindow), LastReadAt: now.Add(-8 * cfg.LivenessWindow),
		PresenceSource: "notifier_live", PresenceStatus: "active", PresenceAgeSeconds: 30,
	}}
	m.Stations = append(m.Stations, newStation(&m, stalled, false, now, cfg, now))
	MarkStale(&m)
	var out strings.Builder
	if err := WriteText(&out, m); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(out.String(), "Fleet: 1 problem") {
		t.Errorf("text header misses the health line: %q", out.String())
	}
	if !strings.Contains(text, "problems:\n    Stalled seat:") {
		t.Errorf("floor section misses the problem rows: %q", text)
	}
}
