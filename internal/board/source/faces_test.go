package source_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

// bdRows is the captured bd list as rows one test can edit.
func bdRows(t *testing.T) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "bd-list-trailer.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// bdEdit edits the captured bd list rows; fn returns the rows it wants
// served, because an append inside fn would rebind only its own slice.
func bdEdit(t *testing.T, fn func(rows []map[string]any) []map[string]any) func(string) string {
	t.Helper()
	return func(string) string {
		rows := fn(bdRows(t))
		out, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
}

// ghEdit edits the captured GraphQL payload's r0 repo node.
func ghEdit(t *testing.T, fn func(r0 map[string]any)) func(string) string {
	t.Helper()
	return func(string) string {
		raw, err := os.ReadFile(filepath.Join("testdata", "github-trailer.json"))
		if err != nil {
			t.Fatal(err)
		}
		var top map[string]any
		if err := json.Unmarshal(raw, &top); err != nil {
			t.Fatal(err)
		}
		r0 := top["data"].(map[string]any)["r0"].(map[string]any)
		fn(r0)
		out, err := json.Marshal(top)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
}

// An unmapped pull-request author is a person on every face: the mark
// "assignee not mapped:" names only a tracker assignee the roster cannot
// resolve, never a PR-only card (review round 2, point B).
func TestPullRequestOnlyCardNeverSaysNotMapped(t *testing.T) {
	// One bead claims PR #34; the PR's author is a login no identity maps.
	gh := ghEdit(t, func(r0 map[string]any) {
		empty := func() map[string]any {
			return map[string]any{"totalCount": 0, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
		}
		r0["pullRequests"] = map[string]any{"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
			map[string]any{"number": 34, "title": "Outsider no bead", "url": "https://github.com/octo-org/demo/pull/34",
				"createdAt": "2026-10-20T09:00:00Z", "updatedAt": "2026-10-22T09:00:00Z",
				"author": map[string]any{"login": "octo-outsider"}, "reviewDecision": nil},
		}}
		r0["merged"] = empty()
		r0["closed"] = empty()
		r0["issues"] = empty()
	})
	bd := bdEdit(t, func(rows []map[string]any) []map[string]any {
		return append(rows,
			map[string]any{"id": "demo-pr34", "title": "Outsider no bead", "status": "in_progress", "priority": 2, "issue_type": "task",
				"owner": "owner@example.com", "created_at": "2026-10-01T12:00:00Z", "created_by": "Demo",
				"updated_at": "2026-10-21T12:00:00Z", "assignee": "alpha", "external_ref": "gh-34"},
		)
	})
	r := fakeRunner{t: t, outputs: trailerOutputs(), edit: map[string]func(string) string{
		"bd --readonly --sandbox list --json --all --limit 0": bd,
		"gh api graphql": gh,
	}}
	m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test"))
	card := cardsByRef(m)["bead:demo-pr34"]
	if card.ID == "" {
		t.Fatalf("no card for bead:demo-pr34")
	}
	for _, mk := range card.Marks {
		if strings.Contains(mk, "not mapped") {
			t.Errorf("PR-only card carries the mark %q", mk)
		}
	}
	text := flowTextOf(t, m)
	if strings.Contains(text, "not mapped") {
		t.Errorf("the text face names a PR author 'not mapped':\n%s", text)
	}
}

// A pull request two beads claim joins neither, and its own card says so in
// words on every face: "Names two tasks: <id>, <id>; joined to neither."
// (review round 2, point D).
func TestContestedPullRequestSaysItInWords(t *testing.T) {
	bd := bdEdit(t, func(rows []map[string]any) []map[string]any {
		return append(rows,
			map[string]any{"id": "demo-h1", "title": "First claim", "status": "in_progress", "priority": 2, "issue_type": "task",
				"owner": "owner@example.com", "created_at": "2026-10-01T12:00:00Z", "created_by": "Demo",
				"updated_at": "2026-10-21T12:00:00Z", "assignee": "alpha", "external_ref": "gh-90"},
			map[string]any{"id": "demo-h2", "title": "Second claim", "status": "in_progress", "priority": 2, "issue_type": "task",
				"owner": "owner@example.com", "created_at": "2026-10-01T12:00:00Z", "created_by": "Demo",
				"updated_at": "2026-10-21T12:00:00Z", "assignee": "alpha", "external_ref": "gh-90"},
		)
	})
	gh := ghEdit(t, func(r0 map[string]any) {
		empty := func() map[string]any {
			return map[string]any{"totalCount": 0, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
		}
		r0["pullRequests"] = empty()
		r0["merged"] = empty()
		r0["closed"] = empty()
		r0["issues"] = map[string]any{"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
			map[string]any{"number": 90, "title": "Shared PR work", "body": "x",
				"url":       "https://github.com/octo-org/demo/issues/90",
				"createdAt": "2026-10-19T09:00:00Z", "updatedAt": "2026-10-21T09:00:00Z",
				"assignees": map[string]any{"nodes": []any{}}},
		}}
	})
	r := fakeRunner{t: t, outputs: trailerOutputs(), edit: map[string]func(string) string{
		"bd --readonly --sandbox list --json --all --limit 0": bd,
		"gh api graphql": gh,
	}}
	m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test"))
	want := "Names two tasks: "
	found := false
	check := func(c board.Card) {
		for _, f := range c.Facts {
			if strings.HasPrefix(f, want) {
				found = true
				if !strings.Contains(f, "demo-h1") || !strings.Contains(f, "demo-h2") || !strings.Contains(f, "joined to neither") {
					t.Errorf("contested line = %q", f)
				}
			}
		}
	}
	for i := range m.Forge {
		check(m.Forge[i])
	}
	for i := range m.Columns {
		for j := range m.Columns[i].Cards {
			check(m.Columns[i].Cards[j])
		}
	}
	if !found {
		var dump []string
		for i := range m.Forge {
			dump = append(dump, m.Forge[i].ID+" facts="+strings.Join(m.Forge[i].Facts, "|"))
		}
		for i := range m.Columns {
			for _, c := range m.Columns[i].Cards {
				dump = append(dump, c.ID+" facts="+strings.Join(c.Facts, "|"))
			}
		}
		t.Errorf("no card says %q; cards: %v", want, dump)
	}
	text := flowTextOf(t, m)
	if !strings.Contains(text, "Names two tasks: ") {
		t.Errorf("the text face has no contested line:\n%s", text)
	}
}

func epicOf(e *board.EpicRef) string {
	if e == nil {
		return "none"
	}
	return e.Title
}

func flowTextOf(t *testing.T, m board.Model) string {
	t.Helper()
	var sb strings.Builder
	if err := board.WriteViewText(&sb, m, "flow"); err != nil {
		t.Fatal(err)
	}
	return sb.String()
}

// The text view prints the same fact lines as the page from the same
// function: a child of an epic says "Part of: <title> (n of m done)" and an
// open issue's fact line carries its age (review round 2, point H).
func TestTextFacePrintsPartOfAndIssueAge(t *testing.T) {
	bd := bdEdit(t, func(rows []map[string]any) []map[string]any {
		return append(rows,
			map[string]any{"id": "demo-e", "title": "Epic one", "status": "open", "priority": 2, "issue_type": "epic",
				"owner": "owner@example.com", "created_at": "2026-10-01T12:00:00Z", "created_by": "Demo",
				"updated_at": "2026-10-21T12:00:00Z", "assignee": "alpha"},
			map[string]any{"id": "demo-child", "title": "Child work", "status": "in_progress", "priority": 2, "issue_type": "task",
				"owner": "owner@example.com", "created_at": "2026-10-01T12:00:00Z", "created_by": "Demo",
				"updated_at": "2026-10-21T12:00:00Z", "assignee": "alpha", "parent": "demo-e", "external_ref": "gh-80"},
		)
	})
	gh := ghEdit(t, func(r0 map[string]any) {
		empty := func() map[string]any {
			return map[string]any{"totalCount": 0, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
		}
		r0["pullRequests"] = empty()
		r0["merged"] = empty()
		r0["closed"] = empty()
		r0["issues"] = map[string]any{"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
			map[string]any{"number": 80, "title": "Issue eighty", "body": "x",
				"url":       "https://github.com/octo-org/demo/issues/80",
				"createdAt": "2026-10-19T09:00:00Z", "updatedAt": "2026-10-21T09:00:00Z",
				"assignees": map[string]any{"nodes": []any{}}},
		}}
	})
	r := fakeRunner{t: t, outputs: trailerOutputs(), edit: map[string]func(string) string{
		"bd --readonly --sandbox list --json --all --limit 0": bd,
		"gh api graphql": gh,
	}}
	t.Logf("BD OUT: %s", bd(""))
	m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test"))
	for _, c := range m.Forge {
		t.Logf("forge card %s facts=%v", c.ID, c.Facts)
	}
	for _, s := range m.Sources {
		t.Logf("source %s coverage=%+v", s.Name, s.Coverage)
	}
	if len(m.Columns) > 0 {
		var refs []string
		for _, col := range m.Columns {
			for _, c := range col.Cards {
				refs = append(refs, c.ID+" epic="+epicOf(c.Epic)+" facts="+strings.Join(c.Facts, "|"))
			}
		}
		t.Logf("cards: %v", refs)
	}
	t.Logf("TEXT:\n%s", flowTextOf(t, m))
	text := flowTextOf(t, m)
	if !strings.Contains(text, "Part of: Epic one (0 of 1 done)") {
		t.Errorf("the text face has no Part of line:\n%s", text)
	}
	if !strings.Contains(text, "Issue #80 · open ") {
		t.Errorf("the issue fact line has no age:\n%s", text)
	}
	card := cardsByRef(m)["bead:demo-child"]
	if card.Epic == nil || card.Epic.Of != 1 {
		t.Fatalf("the child card names no epic: %+v", card.Epic)
	}
	if len(card.Facts) != 1 || !strings.HasPrefix(card.Facts[0], "Issue #80 · open ") {
		t.Errorf("card facts = %v, want the issue line with its age", card.Facts)
	}
}

// The source owns point B: a pull request author no identity maps is a
// contributor, a person on every face, never an unmapped owner. A PR-only
// card (no claiming bead) from an outside login and one from the viewer's
// login say "contributor" and "your account" through marks, text AND page;
// "not mapped" appears nowhere.
func TestPullRequestAuthorIsAContributorOnEveryFace(t *testing.T) {
	gh := ghEdit(t, func(r0 map[string]any) {
		empty := func() map[string]any {
			return map[string]any{"totalCount": 0, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
		}
		r0["pullRequests"] = map[string]any{"totalCount": 2, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
			map[string]any{"number": 34, "title": "Outsider standalone", "body": "standalone PR with no bead",
				"url":       "https://github.com/octo-org/demo/pull/34",
				"createdAt": "2026-10-20T09:00:00Z", "updatedAt": "2026-10-22T09:00:00Z",
				"author": map[string]any{"login": "octo-outsider"}, "reviewDecision": nil},
			map[string]any{"number": 35, "title": "Viewer standalone", "body": "standalone PR by the viewer",
				"url":       "https://github.com/octo-org/demo/pull/35",
				"createdAt": "2026-10-20T09:00:00Z", "updatedAt": "2026-10-22T09:00:00Z",
				"author": map[string]any{"login": "octo-owner"}, "reviewDecision": nil},
		}}
		r0["merged"] = empty()
		r0["closed"] = empty()
		r0["issues"] = empty()
	})
	bd := bdEdit(t, func(rows []map[string]any) []map[string]any {
		return rows
	})
	r := fakeRunner{t: t, outputs: trailerOutputs(), edit: map[string]func(string) string{
		"bd --readonly --sandbox list --json --all --limit 0": bd,
		"gh api graphql": gh,
	}}
	m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test"))

	text := flowTextOf(t, m)
	var page strings.Builder
	if err := board.WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	jsonBytes, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	// The web board has no Work card, so the page names no PR author; it
	// still never says "not mapped".
	if strings.Contains(page.String(), "not mapped") {
		t.Error("the page face says 'not mapped' for a PR author")
	}
	for _, face := range []struct{ name, body string }{{"text", text}, {"model", string(jsonBytes)}} {
		if strings.Contains(face.body, "not mapped") {
			t.Errorf("the %s face says 'not mapped' for a PR author", face.name)
		}
		if !strings.Contains(face.body, "contributor") {
			t.Errorf("the %s face never says 'contributor' for the outside author", face.name)
		}
		if !strings.Contains(face.body, "your account") {
			t.Errorf("the %s face never says 'your account' for the viewer's authorship", face.name)
		}
	}
	for i := range m.Forge {
		for _, mk := range m.Forge[i].Marks {
			if strings.Contains(mk, "not mapped") {
				t.Errorf("PR-only card %s carries the mark %q", m.Forge[i].ID, mk)
			}
		}
	}
}
