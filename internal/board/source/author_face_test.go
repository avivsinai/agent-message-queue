package source_test

import (
	"context"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

// The push words reach every face of a PR-only card (bead
// agent-message-queue-sfci review ruling B): the Needs you row and the card
// both say who pushed, from the one words function at the source. PR #14
// waits on the viewer's review; its author swap keeps the review request.
func TestUnjoinedPullRequestNamesWhoPushedOnEveryFace(t *testing.T) {
	for author, want := range map[string]string{
		"octo-owner":    "pushed from your account",
		"octo-outsider": "pushed by contributor",
	} {
		edit := map[string]func(string) string{
			"gh api graphql": func(string) string { return withPRAuthorFile(t, "github-trailer.json", 14, author) },
		}
		r := fakeRunner{t: t, outputs: trailerOutputs(), edit: edit}
		m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test"))
		found := false
		for _, row := range m.Inbox.Items {
			if row.ID != "forge:github.com/octo-org/demo#14" {
				continue
			}
			found = true
			if row.From != want {
				t.Errorf("author %s: row From = %q, want %q", author, row.From, want)
			}
		}
		if !found {
			t.Errorf("author %s: PR #14 has no Needs you row", author)
		}
		for _, c := range m.Forge {
			if c.ID != "forge:github.com/octo-org/demo#14" {
				continue
			}
			if got := c.Owners[0].Display; got != want[len("pushed "):] {
				t.Errorf("author %s: card owner reads %q, want %q", author, got, want[len("pushed "):])
			}
		}
	}
}
