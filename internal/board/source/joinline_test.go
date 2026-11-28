package source_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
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
