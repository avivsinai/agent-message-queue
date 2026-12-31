package source_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// withPRAuthor rewrites one PR's author login in the captured GraphQL
// payload.
func withPRAuthor(t *testing.T, number int, login string) string {
	t.Helper()
	return withPRAuthorFile(t, "github-graphql.json", number, login)
}

func withPRAuthorFile(t *testing.T, file string, number int, login string) string {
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
	prs := r0["pullRequests"].(map[string]any)
	for _, n := range prs["nodes"].([]any) {
		node := n.(map[string]any)
		if int(node["number"].(float64)) == number {
			author := map[string]any{"login": login}
			node["author"] = author
		}
	}
	out, err := json.Marshal(top)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func readGitHubItem(t *testing.T, edit map[string]func(string) string, refID string) board.Item {
	t.Helper()
	r := fakeRunner{t: t, outputs: githubOutputs(), edit: edit}
	g := demoGitHub()
	res := g.Read(context.Background(), githubEnv(r))
	if res.Status != board.StatusOK {
		t.Fatalf("read: %s %s", res.Status, res.Detail)
	}
	for _, it := range res.Items {
		if it.Ref.Kind == board.RefForge && it.Ref.ID == refID {
			return it
		}
	}
	t.Fatalf("%s not in the read: %d items", refID, len(res.Items))
	return board.Item{}
}

// The author's words on a pull request card (bead agent-message-queue-sfci,
// design card anatomy): "your account" for a PR author that maps to the
// viewer, "contributor" for an outside author. A mapped agent author keeps
// the agent's own owner.
func TestGitHubAuthorWords(t *testing.T) {
	// The fixture's viewer is octo-owner and PR #11's author octo-agent is
	// identity-mapped: the mapped agent owner stands.
	if it := readGitHubItem(t, nil, "github.com/octo-org/demo#11"); it.Owner.Display == "contributor" || it.Owner.Display == "your account" {
		t.Errorf("a mapped agent author reads %q, want the agent's own owner", it.Owner.Display)
	}

	// An outside author with no mapping reads "contributor".
	edit := map[string]func(string) string{
		"gh api graphql": func(string) string { return withPRAuthor(t, 11, "octo-outsider") },
	}
	if it := readGitHubItem(t, edit, "github.com/octo-org/demo#11"); it.Owner.Display != "contributor" {
		t.Errorf("an outside author reads %q, want contributor (login %q stays in evidence)", it.Owner.Display, it.Owner.Display)
	}

	// The viewer's own PR reads "your account".
	edit = map[string]func(string) string{
		"gh api graphql": func(string) string { return withPRAuthor(t, 11, "octo-owner") },
	}
	if it := readGitHubItem(t, edit, "github.com/octo-org/demo#11"); it.Owner.Display != "your account" {
		t.Errorf("the viewer's own PR reads %q, want your account", it.Owner.Display)
	}
}

// Seen in 0.329.0: agents push with the owner's account, and two open pull
// requests with failed checks said "Waits for you". Failed checks (#15) and
// requested changes (#16) are the builder's work whatever account pushed; a
// review requested from the owner (#14) still waits for the owner.
func TestOwnerAccountPullRequestWaitsForTheOwnerOnlyWhenAsked(t *testing.T) {
	for _, tc := range []struct {
		number int
		column board.Column
		flags  []board.Flag
	}{
		{number: 14, column: board.ColumnWaiting, flags: []board.Flag{board.FlagNeedsYou}},
		{number: 15, column: board.ColumnInFlight},
		{number: 16, column: board.ColumnInFlight},
	} {
		r := fakeRunner{t: t, outputs: githubOutputs(), edit: map[string]func(string) string{
			"gh api graphql": func(string) string { return withPRAuthor(t, tc.number, "octo-owner") },
		}}
		m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{demoGitHub()}, board.DefaultConfig(), "test"))
		card := cardsByRef(m)["forge:github.com/octo-org/demo#"+strconv.Itoa(tc.number)]
		if card.Column != tc.column || !slices.Equal(card.Flags, tc.flags) {
			t.Errorf("#%d (%s) is in %q with flags %v, want %q with %v", tc.number, card.Reason.Text, card.Column, card.Flags, tc.column, tc.flags)
		}
	}
}
