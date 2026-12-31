package main

import (
	"context"
	"html"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

// The owner reads Teams, a team page, Rules and Health without seeing
// code: no command field, no code element, no flag and no path. Each row
// reads one page of the live page that the serve handler returns for a
// scratch store with one team record.
func TestPagesShowNoCommandText(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	// The scratch store is a real AMQ base root, set up as amq init does, so
	// the production team writer accepts it.
	base := t.TempDir()
	t.Setenv("AM_BASE_ROOT", base)
	if err := fsq.EnsureRootDirs(base); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(base, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	store.ProjectID = initial.ProjectID
	repo := filepath.Join(t.TempDir(), "proj")
	record, err := team.NewRecord(team.Declaration{
		Schema: team.SchemaVersion, Name: "alpha", Repo: repo, Session: "alpha", State: "open", SubjectDigest: "sha256:" + strings.Repeat("a", 64),
		Lead:       team.Seat{Handle: "alpha-lead", Program: "claude", Model: "claude-opus-5-5", Worktree: repo},
		Coders:     []team.Seat{{Handle: "alpha-1", Program: "codex", Model: "gpt-5.5", Worktree: repo}},
		CreatedUTC: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := team.EnsureRecord(store.BaseRoot, record); err != nil {
		t.Fatal(err)
	}
	// Unread mail keeps both seats on the floor: the team lead, and the
	// base-root mailbox with the same handle, which is no seat in a project
	// with sessions.
	now := time.Now()
	roster := []board.RosterEntry{
		{Handle: "alpha-lead", ValidHandle: true, Counted: true, UnreadCount: 1, OldestUnreadAgeSeconds: 60},
		{Session: "alpha", Handle: "alpha-lead", ValidHandle: true, Counted: true, UnreadCount: 1, OldestUnreadAgeSeconds: 60},
	}
	if err := store.Commit(ctx, board.Acquisition{ProjectID: store.ProjectID, Input: board.Input{Now: now, Config: board.DefaultConfig(),
		Results: []board.NamedResult{{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: now, Roster: roster,
			AMQ: &board.AMQContext{BaseRoot: store.BaseRoot, Sessions: []board.SessionInfo{{Name: ""}, {Name: "alpha"}}}}}}}}); err != nil {
		t.Fatal(err)
	}
	cache := &serveSnapshot{store: &store, now: time.Now, generation: initial.Generation, retro: retroSchedulerForFixture(store)}
	live := board.Live{Load: func() (board.FileConfig, []string) { return board.DefaultFileConfig(), nil }, Now: time.Now, Ctx: ctx,
		Logf: t.Logf, Build: serveBuilder(cache, time.Now, t.Logf, func() { t.Error("unexpected stop") }), ReadyBytes: cache.ready, WriteToken: "write-token"}
	live.ReadRequests()
	w := httptest.NewRecorder()
	live.Handler("token", "host").ServeHTTP(w, httptest.NewRequest("GET", "http://host/token/", nil))
	if w.Code != 200 {
		t.Fatalf("page response = %d", w.Code)
	}
	page := w.Body.String()
	private := []string{base, store.BaseRoot, store.Dir, home, repo}
	for _, row := range []struct {
		name, open string
		want       []string
	}{
		{"Teams", `<section class="view view-team" id="teams"`, []string{">Teams</h1>", `data-team-org-session="alpha"`, ">alpha<"}},
		{"team page", `<article class="team-session" id="team/alpha"`, []string{`<h1 id="heading-team/alpha">alpha</h1>`, "<h2>Mission</h2>", "<h2>Agents</h2>"}},
		{"Rules", `<section class="view" id="rules"`, []string{">Rules</h1>", `class="search view-search" id="rules-search"`, `data-rules-filter="active"`, `data-rules-filter="all"`,
			`<summary class="btn">New standing rule</summary>`, "Standing rules", "One-time instructions"}},
		{"Health", `<section class="view view-status" id="health"`, []string{">Health</h1>", "The board reads its one source in full.", "Snapshot details"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			part := pageElement(page, row.open)
			if part == "" {
				t.Fatalf("page has no %s", row.open)
			}
			for _, want := range row.want {
				if !strings.Contains(part, want) {
					t.Errorf("%s lacks %q", row.name, want)
				}
			}
			if strings.Contains(part, `<article class="card team-other-seat" aria-label="alpha-lead">`) {
				t.Errorf("%s shows the base compatibility mailbox as a seat", row.name)
			}
			for _, markup := range []string{"<textarea readonly", "<code", `class="cmd"`, "cmd-label", "Terminal commands", "Evidence and commands"} {
				if strings.Contains(part, markup) {
					t.Errorf("%s shows command markup %q", row.name, markup)
				}
			}
			text := visibleText(part)
			for _, path := range private {
				if strings.Contains(text, path) {
					t.Errorf("%s shows the path %q", row.name, path)
				}
			}
			if flag := regexp.MustCompile(`(^|\s)--[a-z]`).FindString(text); flag != "" || strings.Contains(text, "amq_context") {
				t.Errorf("%s shows command text: %q", row.name, flag)
			}
			// A command lives only in a copy button's data-command, not
			// even inside a closed disclosure.
			rest := regexp.MustCompile(`\sdata-command="[^"]*"`).ReplaceAllString(part, "")
			if flag := regexp.MustCompile(`[\s(>` + "`" + `]--[a-z]`).FindString(rest); flag != "" || strings.Contains(rest, "amq_context") || strings.Contains(rest, "`amq ") {
				t.Errorf("%s has command text outside a copy button: %q", row.name, flag)
			}
		})
	}
}

// pageElement returns the element that opens with open, up to its own
// closing tag.
func pageElement(page, open string) string {
	start := strings.Index(page, open)
	if start < 0 {
		return ""
	}
	return page[start : start+elementEnd(page[start:])]
}

// elementEnd is the length of the element that markup starts with.
// Elements of the same name may nest inside it.
func elementEnd(markup string) int {
	name := regexp.MustCompile(`^<([a-z0-9]+)`).FindStringSubmatch(markup)[1]
	depth := 0
	for _, at := range regexp.MustCompile(`<(/?)`+name+`\b`).FindAllStringSubmatchIndex(markup, -1) {
		if at[3] > at[2] {
			depth--
		} else {
			depth++
		}
		if depth == 0 {
			return at[1] + strings.Index(markup[at[1]:], ">") + 1
		}
	}
	return len(markup)
}

var (
	detailsTag = regexp.MustCompile(`<details\b[^>]*>`)
	summary    = regexp.MustCompile(`(?s)^<details\b[^>]*>\s*(<summary\b.*?</summary>)`)
	openAttr   = regexp.MustCompile(`\sopen(\s|>|=)`)
)

// visibleText is the text a page shows before the reader opens anything:
// tags, attribute values such as a copy button's command, and the body of a
// closed disclosure do not count.
func visibleText(markup string) string {
	markup = regexp.MustCompile(`(?s)<script\b.*?</script>`).ReplaceAllString(markup, " ")
	for {
		closed := -1
		for _, at := range detailsTag.FindAllStringIndex(markup, -1) {
			if !openAttr.MatchString(markup[at[0]:at[1]]) {
				closed = at[0]
				break
			}
		}
		if closed < 0 {
			break
		}
		end := closed + elementEnd(markup[closed:])
		shown := ""
		if match := summary.FindStringSubmatch(markup[closed:end]); match != nil {
			shown = match[1]
		}
		markup = markup[:closed] + " " + shown + " " + markup[end:]
	}
	return html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(markup, " "))
}
