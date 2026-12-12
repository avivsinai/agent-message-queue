package source_test

import (
	"context"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReviewRemovedBeadThenPR(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	s, err := board.NewStore(base, id, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err = s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		r := fakeRunner{t: t, outputs: trailerOutputs(), edit: map[string]func(string) string{}}
		if i == 0 {
			r.edit["bd --readonly --sandbox list --json --all --limit 0"] = func(s string) string { return strings.ReplaceAll(s, "demo-g2", "demo-missing") }
		}
		if i == 1 {
			r.edit["gh api graphql"] = func(s string) string { return withPRBody(t, 17, "Summary\n\nBead: demo-missing\n") }
		}
		r.outputs["bd --readonly --sandbox list --all --id demo-missing --json --brief --limit 0"] = "bd-lookup-empty.json"
		r.outputs["bd --readonly --sandbox list --all --id demo-g2 --json --brief --limit 0"] = "bd-lookup-empty.json"
		env := githubEnv(r)
		env.Now = func() time.Time { return githubNow.Add(time.Duration(i) * time.Minute) }
		input := board.Acquire(ctx, env, []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test")
		if input.Results[0].Result.Status != board.StatusOK || input.Results[0].Result.Coverage.Partial() {
			t.Fatalf("bad coverage %+v", input.Results[0].Result.Coverage)
		}
		if _, seen := input.Known["demo-missing"]; seen != (i == 0) {
			t.Fatal("invalid fixture", i, seen)
		}
		state, err = s.CommitState(ctx, board.Acquisition{ProjectID: state.ProjectID, Input: input})
		if err != nil {
			t.Fatal(err)
		}
	}
	m := state.Project(board.DefaultConfig(), githubNow.Add(time.Minute), "test")
	var card board.Card
	all := append([]board.Card{}, m.Forge...)
	for _, col := range m.Columns {
		all = append(all, col.Cards...)
	}
	for _, c := range all {
		for _, it := range c.Items {
			if it.Ref.String() == "forge:github.com/octo-org/demo#17" {
				card = c
			}
		}
	}
	if card.ID == "" || len(card.Items) != 1 {
		t.Fatalf("missing standalone PR: %+v", card)
	}
	if !strings.Contains(strings.Join(card.Facts, " "), "demo-missing is not in the tracker") {
		t.Fatalf("current tracker no longer has bead, standalone PR card %q, items %d, facts %q, historical Known value %q", card.ID, len(card.Items), card.Facts, state.Input.Known["demo-missing"])
	}
}
