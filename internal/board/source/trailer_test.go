package source_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

// The join rules of the one-card work (bead agent-message-queue-sfci,
// ruling 1): a pull request body line that is exactly "Bead: <id>" is the
// same work as that bead; two different lines join nothing; a bare mention
// in prose stays a names note.
func trailerOutputs() map[string]string {
	return map[string]string{
		"git remote get-url origin":                           "origin-url.txt",
		"gh config get user -h github.com":                    "gh-user.txt",
		"gh api graphql":                                      "github-trailer.json",
		"bd --readonly --sandbox info --json":                 "bd-info.json",
		"bd --readonly --sandbox list --json --all --limit 0": "bd-list-trailer.json",
		beadLookupPR: "bd-lookup-empty.json",
	}
}

// trailerBoard builds the model from the one-card fixtures.
func trailerBoard(t *testing.T, runners ...fakeRunner) map[string]board.Card {
	t.Helper()
	r := fakeRunner{t: t, outputs: trailerOutputs()}
	for _, extra := range runners {
		r.edit = extra.edit
	}
	m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test"))
	return cardsByRef(m)
}

// Row (b): the Bead: trailer joins, and a bare mention does not.
func TestGitHubBeadTrailerJoinsOneBeadAndBareMentionDoesNot(t *testing.T) {
	cards := trailerBoard(t)

	c := cards["bead:demo-g1"]
	if c.ID == "" {
		t.Fatalf("no card for bead:demo-g1")
	}
	if len(c.Items) != 2 {
		t.Fatalf("demo-g1 card holds %d items, want the bead and PR #15 joined by the trailer", len(c.Items))
	}
	for _, it := range c.Items {
		if it.Ref.String() == "forge:github.com/octo-org/demo#15" {
			continue
		}
		if it.Ref.Kind != board.RefBead {
			t.Errorf("unexpected card member %s", it.Ref.String())
		}
	}
	// A bare mention in prose is a names note, never a join: PR #17's body
	// only mentions demo-g2.
	if c := cards["bead:demo-g2"]; len(c.Items) != 1 {
		t.Errorf("demo-g2 holds %d items, want 1: a bare mention joins nothing", len(c.Items))
	}
	pr := cards["forge:github.com/octo-org/demo#17"]
	if pr.ID == "" || len(pr.Items) != 1 {
		t.Fatalf("PR #17 lost its own card: %+v", pr)
	}
	if !hasToken(pr, "bead:demo-g2", "body mention") {
		t.Errorf("PR #17 related = %+v, want the body-mention names note", pr.Related)
	}
}

// Row (c): two different Bead: lines in one body join nothing, and the
// side sheet says why: the refused lines read as related references and
// the card carries the refusal note.
func TestGitHubTwoBeadLinesJoinNothing(t *testing.T) {
	cards := trailerBoard(t)

	// demo-g1 still joins its own trailer PR #15: the refused claim on #16
	// does not touch the good one.
	if c := cards["bead:demo-g1"]; len(c.Items) != 2 {
		t.Errorf("demo-g1 holds %d items, want 2 (bead and PR #15): the refusal is PR #16's alone", len(c.Items))
	}
	pr := cards["forge:github.com/octo-org/demo#16"]
	if pr.ID == "" || len(pr.Items) != 1 {
		t.Fatalf("PR #16 lost its own card: %+v", pr)
	}
	for _, ref := range []string{"bead:demo-g1", "bead:demo-g2"} {
		if !hasToken(pr, ref, "pr_trailer") {
			t.Errorf("PR #16 related = %+v, want the refused line for %s", pr.Related, ref)
		}
	}
	if text := cardText(pr); !strings.Contains(text, "two different beads join nothing") {
		t.Errorf("PR #16 card text = %q, want the refusal note", text)
	}
}

// The line shape: the whole line, trimmed. Shapes the live board taught
// (a lowercase line, prose with the prefix, one bead named twice) ride the
// same Build boundary the board reads.
func TestGitHubBeadTrailerLineShape(t *testing.T) {
	cases := []struct {
		body string
		want int // items on the demo-g1 card: 2 joined, 1 not
	}{
		{"Summary\n\nBead: demo-g1\n", 2},
		{"Bead: demo-g1  \n", 2}, // trailing spaces join (ruling C)
		{"\tBead: demo-g1\n", 1}, // a leading tab does not
		{"Bead: demo-g1\nBead: demo-g1\n", 2},
		{"Bead: demo-g1\nBead: demo-g2\n", 1},
		{"see Bead: demo-g1 in the notes\n", 1},
		{"bead: demo-g1\n", 1},
		{"Bead: no-such-bead\n", 1},
		{"Beads: demo-g1\nBead: demo-g1\n", 2},
	}
	for _, tc := range cases {
		r := fakeRunner{t: t, outputs: trailerOutputs(), edit: map[string]func(string) string{
			"gh api graphql": func(string) string {
				return withPRBody(t, 15, tc.body)
			},
		}}
		m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test"))
		c := cardsByRef(m)["bead:demo-g1"]
		if len(c.Items) != tc.want {
			t.Errorf("body %q: demo-g1 card holds %d items, want %d", tc.body, len(c.Items), tc.want)
		}
	}
}

// Live board 2026-12-11: a PR whose only Bead trailer did not exist showed
// just its forge ref. Complete tracker coverage must name that error; a failed
// tracker read proves only that the trailer is unverified.
func TestGitHubMissingBeadTrailerNamesTheCorrection(t *testing.T) {
	missing := func(t *testing.T, failTracker bool) (board.Card, string) {
		t.Helper()
		r := fakeRunner{t: t, outputs: trailerOutputs(), edit: map[string]func(string) string{
			"gh api graphql": func(string) string { return withPRBody(t, 15, "Summary\n\nBead: demo-missing\n") },
		}}
		r.outputs["bd --readonly --sandbox list --all --id demo-missing --json --brief --limit 0"] = "bd-lookup-empty.json"
		if failTracker {
			r.fail = map[string]error{"bd --readonly --sandbox list --json --all --limit 0": errors.New("tracker unavailable")}
		}
		m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test"))
		return cardsByRef(m)["forge:github.com/octo-org/demo#15"], flowTextOf(t, m)
	}

	pr, text := missing(t, false)
	want := "Bead: demo-missing is not in the tracker; edit the PR trailer to name an existing bead."
	if !slices.Contains(pr.Facts, want) || !strings.Contains(text, want) {
		t.Fatalf("missing trailer card facts = %v and Flow text = %q, want %q", pr.Facts, text, want)
	}

	pr, text = missing(t, true)
	if strings.Contains(strings.Join(pr.Facts, " "), "not in the tracker") || strings.Contains(text, "not in the tracker") {
		t.Fatalf("partial tracker coverage claimed a missing bead: facts=%v text=%q", pr.Facts, text)
	}

	cards := trailerBoard(t)
	joined := cards["bead:demo-g1"]
	if len(joined.Items) != 2 || slices.Contains(joined.Facts, want) {
		t.Fatalf("correcting the trailer did not restore the joined card: %+v", joined)
	}
}

// withPRBody rewrites PR number's body in the captured GraphQL payload.
func withPRBody(t *testing.T, number int, body string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "github-trailer.json"))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	data := top["data"].(map[string]any)
	r0 := data["r0"].(map[string]any)
	prs := r0["pullRequests"].(map[string]any)
	nodes := prs["nodes"].([]any)
	for _, n := range nodes {
		node := n.(map[string]any)
		if int(node["number"].(float64)) == number {
			node["body"] = body
		}
	}
	out, err := json.Marshal(top)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// The stage reads ALL members of the group (review P1-A): a PR joined by
// its Bead: line is a member, so an open one holds the card In review
// whatever the bead says, and a merged one with the bead still active is
// Shipped. The rows run the real path: source items through Build and
// placement, never a hand-set stage.
func TestGitHubTrailerJoinedPRSetsTheStage(t *testing.T) {
	t.Run("open PR by trailer holds the card In review", func(t *testing.T) {
		cards := trailerBoard(t)
		c := cards["bead:demo-g1"]
		if c.ID == "" || len(c.Items) != 2 {
			t.Fatalf("demo-g1 card = %+v, want the bead and its trailer PR", c)
		}
		if c.Stage != board.StageInReview {
			t.Errorf("stage = %v, want In review: an open PR is not shipped work", c.Stage)
		}
	})
	t.Run("merged PR by trailer ships the active bead's card", func(t *testing.T) {
		r := fakeRunner{t: t, outputs: trailerOutputs(), edit: map[string]func(string) string{
			"gh api graphql": func(string) string {
				// The open alias drops #15 (states: OPEN); the merged
				// alias gains it, as GitHub returns it.
				return moveToMerged(t, "github-trailer.json", 15, "2026-10-22T11:00:00Z")
			},
		}}
		m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test"))
		c := cardsByRef(m)["bead:demo-g1"]
		if c.ID == "" || len(c.Items) != 2 {
			t.Fatalf("demo-g1 card = %+v, want the bead and its trailer PR", c)
		}
		if c.Stage != board.StageShipped {
			t.Errorf("stage = %v, want Shipped: the merged PR proves the work shipped", c.Stage)
		}
	})
	t.Run("closed bead with an open trailer PR stays In review", func(t *testing.T) {
		r := fakeRunner{t: t, outputs: trailerOutputs(), edit: map[string]func(string) string{
			"bd --readonly --sandbox list --json --all --limit 0": func(string) string {
				return withBeadStatus(t, "demo-g1", "closed")
			},
		}}
		m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test"))
		// The closed bead moves to Historical; the joined card keeps its
		// id and the open PR holds In review.
		c := cardsByRef(m)["bead:demo-g1"]
		if c.ID == "" {
			c = cardsByRef(m)["forge:github.com/octo-org/demo#15"]
		}
		if c.ID == "" || len(c.Items) != 2 {
			t.Fatalf("demo-g1 card = %+v, want the bead and its trailer PR", c)
		}
		if c.Stage != board.StageInReview {
			t.Errorf("stage = %v, want In review: the PR is open, the fact line must not contradict the stage", c.Stage)
		}
	})
	t.Run("merged PR joined by external_ref ships the active bead's card", func(t *testing.T) {
		r := fakeRunner{t: t, outputs: githubOutputs(), edit: map[string]func(string) string{
			"gh api graphql": func(string) string {
				return moveToMerged(t, "github-graphql.json", 15, "2026-10-22T11:00:00Z")
			},
		}}
		m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test"))
		c := cardsByRef(m)["bead:demo-g1"]
		if c.ID == "" || len(c.Items) != 2 {
			t.Fatalf("demo-g1 card = %+v, want the bead and its external_ref PR", c)
		}
		if c.Stage != board.StageShipped {
			t.Errorf("stage = %v, want Shipped: the merged PR proves the work shipped", c.Stage)
		}
	})
}

// moveToMergedFile moves one pull request from the open list to the merged
// list in a captured GraphQL payload, as GitHub's states split returns it.
func moveToMerged(t *testing.T, file string, number int, mergedAt string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	data := top["data"].(map[string]any)
	r0 := data["r0"].(map[string]any)
	open := r0["pullRequests"].(map[string]any)["nodes"].([]any)
	var kept []any
	var moved map[string]any
	for _, n := range open {
		node := n.(map[string]any)
		if int(node["number"].(float64)) == number {
			node["mergedAt"] = mergedAt
			delete(node, "reviewDecision")
			delete(node, "reviewRequests")
			moved = node
			continue
		}
		kept = append(kept, node)
	}
	if moved == nil {
		t.Fatalf("PR %d not in the open list", number)
	}
	r0["pullRequests"].(map[string]any)["nodes"] = kept
	if _, ok := r0["merged"]; !ok {
		r0["merged"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}, "totalCount": 0, "nodes": []any{}}
	}
	mergedList := r0["merged"].(map[string]any)["nodes"].([]any)
	r0["merged"].(map[string]any)["nodes"] = append(mergedList, map[string]any{
		"number":      moved["number"],
		"title":       moved["title"],
		"body":        moved["body"],
		"url":         moved["url"],
		"headRefName": moved["headRefName"],
		"baseRefName": moved["baseRefName"],
		"createdAt":   moved["createdAt"],
		"updatedAt":   moved["updatedAt"],
		"mergedAt":    mergedAt,
		"author":      moved["author"],
	})
	out, err := json.Marshal(top)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// withBeadStatus rewrites one bead's status in the captured bd list.
func withBeadStatus(t *testing.T, id, status string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "bd-list-trailer.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row["id"] == id {
			row["status"] = status
		}
	}
	out, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
