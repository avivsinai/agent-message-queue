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

// The join line is the WHOLE line: "Bead: <id>" at column 0; only a
// trailing CR or trailing spaces are ignored. A line with leading spaces
// does not join (bead agent-message-queue-sfci review ruling C). It is read
// at the source, so the claim is the same on every face.
func TestBeadJoinLineIsTheWholeLine(t *testing.T) {
	edit := func(body string) func(string) string {
		return func(string) string {
			raw, err := os.ReadFile(filepath.Join("testdata", "github-graphql.json"))
			if err != nil {
				t.Fatal(err)
			}
			var top map[string]any
			if err := json.Unmarshal(raw, &top); err != nil {
				t.Fatal(err)
			}
			data := top["data"].(map[string]any)
			r0 := data["r0"].(map[string]any)
			nodes := r0["pullRequests"].(map[string]any)["nodes"].([]any)
			for _, n := range nodes {
				node := n.(map[string]any)
				if int(node["number"].(float64)) == 11 {
					node["body"] = body
				}
			}
			out, err := json.Marshal(top)
			if err != nil {
				t.Fatal(err)
			}
			return string(out)
		}
	}
	for body, want := range map[string]bool{
		"fix the thing\n\nBead: demo-g1\r":  true,  // trailing CR joins
		"fix the thing\n\nBead: demo-g1   ": true,  // trailing spaces join
		"fix the thing\n\n  Bead: demo-g1":  false, // leading spaces do not
		"fix the thing\n\n\tBead: demo-g1":  false, // a tab does not either
	} {
		r := fakeRunner{t: t, outputs: githubOutputs(), edit: map[string]func(string) string{
			"gh api graphql": edit(body),
		}}
		g := demoGitHub()
		res := g.Read(context.Background(), githubEnv(r))
		if res.Status != board.StatusOK {
			t.Fatalf("read: %s %s", res.Status, res.Detail)
		}
		joined := false
		for _, it := range res.Items {
			if it.Ref.Kind != board.RefForge || it.Ref.ID != "github.com/octo-org/demo#11" {
				continue
			}
			for _, rel := range it.Relations {
				if rel.Kind == board.RelationSameWork && rel.Basis == "pr_trailer" {
					joined = true
				}
			}
		}
		if joined != want {
			t.Errorf("body %q joined = %v, want %v", strings.ReplaceAll(body, "\n", "\\n"), joined, want)
		}
	}
}


// Two pull requests that name the same bead BOTH join (bead
// agent-message-queue-sfci ruling D): a fix and its follow-up are one
// piece of work. Two beads claiming one PR stays refused (design 4.3):
// each bead shows the PR as an ambiguous related reference.
func TestTwoPullRequestsNamingOneBeadJoin(t *testing.T) {
	edit := func(string) string {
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
		nodes := r0["pullRequests"].(map[string]any)["nodes"].([]any)
		for _, n := range nodes {
			node := n.(map[string]any)
			if int(node["number"].(float64)) == 16 {
				node["body"] = "fix the follow-up\n\nBead: demo-g1"
			}
		}
		out, err := json.Marshal(top)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	r := fakeRunner{t: t, outputs: trailerOutputs(), edit: map[string]func(string) string{"gh api graphql": edit}}
	m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test"))
	c := cardsByRef(m)["bead:demo-g1"]
	if len(c.Items) != 3 {
		t.Fatalf("demo-g1 card holds %d items, want the bead and both PRs", len(c.Items))
	}
	refs := map[string]bool{}
	for _, it := range c.Items {
		refs[it.Ref.String()] = true
	}
	for _, want := range []string{"bead:demo-g1", "forge:github.com/octo-org/demo#15", "forge:github.com/octo-org/demo#16"} {
		if !refs[want] {
			t.Errorf("card members = %v, want %s among them", refs, want)
		}
	}
	for _, ref := range []string{"forge:github.com/octo-org/demo#15", "forge:github.com/octo-org/demo#16"} {
		if _, ok := cardsByRef(m)[ref]; ok {
			t.Errorf("%s kept its own card beside the bead card", ref)
		}
	}
	// Two beads claiming one PR stays refused: each bead shows the PR as an
	// ambiguous related reference, no merge.
	refuse := func(string) string { return withBeadExternalRef(t, "demo-g1 demo-g2", "gh-15") }
	r2 := fakeRunner{t: t, outputs: trailerOutputs(), edit: map[string]func(string) string{"bd --readonly --sandbox list --json --all --limit 0": refuse}}
	m2 := board.Build(board.Acquire(context.Background(), githubEnv(r2), []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test"))
	cards := cardsByRef(m2)
	if g1 := cards["bead:demo-g1"]; len(g1.Items) != 1 {
		t.Errorf("demo-g1 card holds %d items, want the bead alone (two beads claim PR #15)", len(g1.Items))
	}
	for _, id := range []string{"bead:demo-g1", "bead:demo-g2"} {
		c := cards[id]
		ambiguous := false
		for _, tok := range c.Related {
			if tok.Ref.String() == "forge:github.com/octo-org/demo#15" && tok.Ambiguous {
				ambiguous = true
			}
		}
		if !ambiguous {
			t.Errorf("%s names PR #15 without the ambiguous mark", id)
		}
	}
}

// withBeadExternalRef sets one bead's external_ref in the captured bd list.
func withBeadExternalRef(t *testing.T, id, ref string) string {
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
		for _, one := range strings.Fields(id) {
			if row["id"] == one {
				row["external_ref"] = ref
			}
		}
	}
	out, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
