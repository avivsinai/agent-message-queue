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
func trailerBoard(t *testing.T) map[string]board.Card {
	t.Helper()
	r := fakeRunner{t: t, outputs: trailerOutputs()}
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
		{"\tBead: demo-g1  \n", 2},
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
