package board

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// PR #1202 review: unbounded source titles wrapped over the board. All
// sources share the renderer's control neutralization and title limit.
func TestTextBoundsSourceTitlesAndMarksInferredOwners(t *testing.T) {
	bead, _ := Bead("demo-a1")
	goal, _ := CodexGoal("019f0000-0000-7000-8000-000000000001")
	bad := "\x1b[31m" + strings.Repeat("界", 300) + "\r\nforged line"
	var results []NamedResult
	for i, name := range []string{"beads", "codex-goals"} {
		ref := []Ref{bead, goal}[i]
		results = append(results, NamedResult{Name: name, Result: Result{Status: StatusOK, Items: []Item{{Ref: ref, Title: bad, State: StateActive, Owner: Owner{Kind: OwnerUnmapped}}}}})
	}
	model := Build(Input{Results: results, Config: DefaultConfig(), Now: time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)})
	var out strings.Builder
	for _, col := range model.Columns {
		for _, c := range col.Cards {
			if err := WriteCardText(&out, model, c, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	text := out.String()
	if strings.ContainsAny(text, "\x1b\r") || strings.Contains(text, "forged line") || !strings.Contains(text, "inferred (owner)") {
		t.Fatalf("unsafe title or missing owner qualifier: %q", text)
	}
	titles := 0
	for _, line := range strings.Split(text, "\n") {
		if title, ok := strings.CutPrefix(line, "  * "); ok {
			titles++
			if !utf8.ValidString(title) || utf8.RuneCountInString(title) != 160 || !strings.HasSuffix(title, "…") {
				t.Errorf("title not bounded safely: %q", title)
			}
		}
	}
	if titles != 2 {
		t.Fatalf("rendered %d source titles, want 2", titles)
	}
}

// Review finding: clean returned invalid UTF-8, such as a raw 0x9b byte, unchanged through its fast path.
func TestCleanReplacesInvalidUTF8C1Bytes(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"a\x9b2Jb", "a\uFFFD2Jb"},
		{"\x9d0;x\x9c", "\uFFFD0;x\uFFFD"},
	} {
		got := clean(tc.raw)
		if got != tc.want || !utf8.ValidString(got) {
			t.Errorf("clean(%q) = %q, want valid UTF-8 %q without a raw C1 byte", tc.raw, got, tc.want)
		}
	}
}

// Review finding: the older-obligation print emitted an unclean participant label.
func TestOlderObligationCleansParticipantLabel(t *testing.T) {
	var b strings.Builder
	writeInbox(&b, Inbox{Older: &OlderObligations{Agents: []OlderAgent{{
		Participant: Participant{Session: "alpha", Handle: "worker\x1b[2J"}, Count: 1, State: OlderSeatLive,
	}}}}, time.Now(), true)
	text := b.String()
	if strings.Contains(text, "\x1b") || !strings.Contains(text, "worker?[2J in alpha") {
		t.Fatalf("older-obligation text did not clean the participant label: %q", text)
	}
}

func TestAgeReadsInWordsWithUnits(t *testing.T) {
	// Lead ruling on the sfci card work: ages read with a space and a full
	// unit word, and one helper owns every face's duration words.
	for d, want := range map[time.Duration]string{
		30 * time.Second:                "<1 min",
		time.Minute:                     "1 min",
		4 * time.Minute:                 "4 min",
		59 * time.Minute:                "59 min",
		time.Hour:                       "1 h",
		19 * time.Hour:                  "19 h",
		47 * time.Hour:                  "47 h",
		48 * time.Hour:                  "2 d",
		127 * 24 * time.Hour:            "127 d",
		127*24*time.Hour + 19*time.Hour: "127 d",
	} {
		if got := age(d); got != want {
			t.Errorf("age(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestSentence(t *testing.T) {
	long := strings.Repeat("word ", 60)
	for _, tc := range []struct{ name, in, want string }{
		// Finish review 2026-11-02: summaries cut at the limit ended on a dangling word.
		{"long sentence ends at a clause", "The owner approves a tool call from the phone, the terminal dialog closes at once, and the board shows the outcome beside the request without a second refresh.", "The owner approves a tool call from the phone, the terminal dialog closes at once…"},
		// Code review 2026-11-02: every first word was upper-cased ("IOS", "Npm").
		{"own case kept without a label", "iOS build breaks on the second run. More text.", "iOS build breaks on the second run."},
		{"bead label", "User outcome: the owner sees one sentence per card. Gap: none.", "The owner sees one sentence per card."},
		{"pr heading and bullets", "## Summary\n\n- Adds a `--port` flag to the [relay](http://x) so it listens elsewhere.\n- Docs.", "Adds a --port flag to the relay so it listens elsewhere."},
		{"semicolon", "Fix the clock; add a test", "Fix the clock"},
		{"label alone on its paragraph", "User outcome:\n\nThe owner sees one sentence.", "The owner sees one sentence."},
		{"bold label alone", "**User outcome:**\n\nThe owner sees one sentence.", "The owner sees one sentence."},
		{"empty label", "Gap: \n\nX marks it.", "X marks it."},
		{"html comment and closes line", "<!-- Describe the change -->\nCloses #12\n\nAdds the relay flag. More text.", "Adds the relay flag."},
		{"semicolon inside code", "Fix the `a; b` parsing. Later.", "Fix the a; b parsing."},
		{"bullets join", "- Adds a flag\n- Updates the docs", "Adds a flag; Updates the docs"},
		// Seen in 0.329.0: a headline ended with "(e.g.".
		{"abbreviations end no sentence", "Run the edge in the cloud (e.g. Nomad, systemd, etc. on one host) vs. at home, i.e. behind a proxy. More text.", "Run the edge in the cloud (e.g. Nomad, systemd, etc. on one host) vs. at home, i.e. behind a proxy."},
		{"etc. can end a sentence", "Reads logs, traces, etc. More text.", "Reads logs, traces, etc."},
		{"empty", "  \n", ""},
		{"long", long, "word" + strings.Repeat(" word", 22) + "…"},
	} {
		got := Sentence(tc.in)
		if got != tc.want {
			t.Errorf("%s: Sentence = %q, want %q", tc.name, got, tc.want)
		}
		if utf8.RuneCountInString(got) > SentenceLimit {
			t.Errorf("%s: %d runes", tc.name, utf8.RuneCountInString(got))
		}
	}
}

func TestTextShowsCardSummaryUnderTitle(t *testing.T) {
	bead, _ := Bead("demo-a1")
	m := Build(Input{Results: []NamedResult{{Name: "beads", Result: Result{Status: StatusOK, Items: []Item{{Ref: bead, Title: "Deliver", State: StateActive, Owner: Owner{Kind: OwnerAgent, Handle: "w"}, Evidence: []Evidence{{Field: FieldSummary, Text: "User outcome: the owner sees one line."}}}}}}}, Config: DefaultConfig(), Now: time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)})
	var out strings.Builder
	for _, col := range m.Columns {
		for _, card := range col.Cards {
			if err := WriteCardText(&out, m, card, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !strings.Contains(out.String(), "  * Deliver\n    The owner sees one line.\n") {
		t.Fatalf("summary not under the title: %q", out.String())
	}
}

// m0ef round six, live Floor: a status whose record carries no set time is
// an older note only ("set at an unknown time"), printed once; it never
// carries the presence heartbeat's age as its own.
func TestTextShowsUnknownTimeStatusOnceAsOlderNote(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	a := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "worker", ValidHandle: true, Counted: true,
		PresenceSource: "notifier_live", PresenceStatus: "reviewing the diff", PresenceAgeSeconds: 90,
	}}
	st := newStation(&Model{}, a, false, now, cfg, now)
	m := Model{GeneratedAt: now, Config: DefaultConfig(), PublishedAt: now.Add(-time.Minute), Stations: []Station{st}}
	var out strings.Builder
	if err := WriteText(&out, m); err != nil {
		t.Fatal(err)
	}
	line := ""
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.Contains(l, "worker") {
			line = l
			break
		}
	}
	if strings.Count(line, "reviewing the diff") != 1 {
		t.Fatalf("status not printed exactly once: %q", line)
	}
	if !strings.Contains(line, "older notes: status “reviewing the diff (set at an unknown time)”") {
		t.Errorf("text lost the older-notes status: %q", line)
	}
	if strings.Contains(line, "<1 min ago”)") || strings.Contains(line, "ago”") {
		t.Errorf("older-notes status carries a fresh age: %q", line)
	}
}

// A published read can be minutes old without being trusted
// as the current Floor. Text names the facts' age before anything else.
func TestTextStartsWithSnapshotAge(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	m := Model{GeneratedAt: now, Config: DefaultConfig(), PublishedAt: now.Add(-2 * time.Minute)}
	MarkStale(&m)
	if m.Stale || m.PublishedAgeSeconds != 120 {
		t.Fatalf("recent view: stale=%v age=%d", m.Stale, m.PublishedAgeSeconds)
	}
	var out strings.Builder
	if err := WriteText(&out, m); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(out.String(), "Published ") || strings.HasPrefix(out.String(), "STALE") {
		t.Fatalf("fresh text changed by the freshness marker: %q", out.String())
	}
	m.PublishedAt = now.Add(-2 * time.Hour)
	MarkStale(&m)
	if !m.Stale || m.PublishedAgeSeconds != 7200 {
		t.Fatalf("old view: stale=%v age=%d", m.Stale, m.PublishedAgeSeconds)
	}
	out.Reset()
	if err := WriteText(&out, m); err != nil {
		t.Fatal(err)
	}
	if first, _, _ := strings.Cut(out.String(), "\n"); first != "STALE: published 2 h ago (2026-11-25T10:00:00Z). Every number below is from then. Run amq-board sync." {
		t.Fatalf("the text view's first line is not the staleness line: %q", first)
	}
	// The formatter prints what the model decided: an injected stale verdict
	// prints even where the freshness bound alone would call it fresh, and a
	// false verdict never prints.
	injected := Model{GeneratedAt: now, Config: DefaultConfig(), PublishedAt: now.Add(-2 * time.Minute), Stale: true}
	out.Reset()
	if err := WriteText(&out, injected); err != nil {
		t.Fatal(err)
	}
	if first, _, _ := strings.Cut(out.String(), "\n"); !strings.HasPrefix(first, "STALE: published 2 min ago") {
		t.Fatalf("injected stale verdict lost its line: %q", first)
	}
	m.Stale = false
	out.Reset()
	if err := WriteText(&out, m); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(out.String(), "STALE") {
		t.Fatalf("false verdict printed a line: %q", out.String())
	}
	if err := checkFreshness(Snapshot{PublishedAt: now}, DefaultConfig(), now); err != nil {
		t.Fatal(err)
	}
	if err := checkFreshness(Snapshot{PublishedAt: now}, DefaultConfig(), now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
}

func TestBoardFirstLookShowsEachAttentionCardOnce(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	m := Model{Project: "demo", Config: DefaultConfig(), GeneratedAt: now, PublishedAt: now, Stations: []Station{},
		Inbox:   Inbox{Items: []OwnerItem{{ID: "0", Title: "Owner approval"}}},
		Sources: []SourceView{{Name: "tracker", Status: StatusDegraded}},
	}
	blocked := StageView{ID: StageBlocked, Title: "Blocked"}
	for i := range 7 {
		id := fmt.Sprint(i)
		title := "Change " + id
		if i == 0 {
			title = "Owner approval"
		}
		m.Forge = append(m.Forge, Card{ID: id, Title: title})
		blocked.CardIDs = append(blocked.CardIDs, id)
	}
	m.Flow = []StageView{blocked}
	var out strings.Builder
	if err := WriteText(&out, m); err != nil {
		t.Fatal(err)
	}
	const last = "more: --view flow|floor|cost|requests|sources|next · --task ID · --json\n"
	text := out.String()
	tail := text
	for _, part := range []string{"needs you 1", "== Inbox ==", "Owner approval", "== Floor ==", "== Flow ==", "Blocked 7", "Change 1", "Change 5", "+1 more", "No token usage", "sources: tracker degraded", last} {
		var found bool
		_, tail, found = strings.Cut(tail, part)
		if !found {
			t.Fatalf("missing or misplaced %q in %s", part, text)
		}
	}
	if tail != "" || strings.Count(text, "Owner approval") != 1 || strings.Count(text, "\n== ") != 3 || strings.Contains(text, "Change 6") {
		t.Fatalf("unexpected first look:\n%s", text)
	}
}

// Independent x36b.17 terminal review: at 80 columns the overview wrapped
// source titles and printed long answer commands among the owner rows.
func TestBoardFirstLookFitsTerminalAndKeepsAnswersInInbox(t *testing.T) {
	const columns = 80
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	title := "Choose " + strings.Repeat("界", 300)
	command := "amq reply --id choice --body '" + strings.Repeat("answer ", 30) + "'"
	m := Model{Project: "demo", Config: DefaultConfig(), GeneratedAt: now, PublishedAt: now,
		Inbox: Inbox{Items: []OwnerItem{{
			Kind: "question", Title: title, From: "lead", Blocking: true, Since: now.Add(-time.Hour),
			Answer: []Action{{Command: command}},
		}}},
	}
	var terminal, pipe, detail strings.Builder
	if err := writeOverview(&terminal, m, columns); err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(terminal.String(), "\n") {
		// This fixture's CJK character occupies two cells.
		if cells := utf8.RuneCountInString(line) + strings.Count(line, "界"); cells > columns {
			t.Errorf("terminal row is %d cells: %q", cells, line)
		}
	}
	if !strings.Contains(terminal.String(), "from lead · [blocking] · 1 h · Choose ") ||
		!strings.Contains(terminal.String(), "界…\n") ||
		!strings.Contains(terminal.String(), "details: amq-board --view inbox") {
		t.Errorf("terminal overview lost the question or Inbox pointer:\n%s", terminal.String())
	}
	if err := WriteText(&pipe, m); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pipe.String(), title) || strings.Contains(pipe.String(), "amq reply") ||
		strings.Contains(terminal.String(), "amq reply") {
		t.Error("the default view must keep the whole piped title and leave the answer in the detail view")
	}
	if err := WriteViewText(&detail, m, "inbox"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail.String(), "\n    answer: "+command+"\n") {
		t.Error("the Inbox view lost the whole answer command on its own line")
	}
}
