package source_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestReviewContestedExistingTrailer(t *testing.T) {
	r := fakeRunner{t: t, outputs: trailerOutputs(), edit: map[string]func(string) string{
		"bd --readonly --sandbox list --json --all --limit 0": func(s string) string {
			var rows []map[string]any
			if err := json.Unmarshal([]byte(s), &rows); err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row["id"] == "demo-g1" || row["id"] == "demo-g2" {
					row["external_ref"] = "gh-15"
				}
			}
			data, err := json.Marshal(rows)
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}}}
	in := board.Acquire(context.Background(), githubEnv(r), []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}, board.DefaultConfig(), "test")
	b := in.Results[0].Result
	if b.BeadIDs["demo-g1"] == "" || b.Status != board.StatusOK || b.Coverage.Partial() {
		t.Fatal("invalid tracker fixture")
	}
	m := board.Build(in)
	rendered := flowTextOf(t, m)
	for name, rendered := range map[string]string{"direct": rendered, "stored": commitAndProjectFlow(t, in)} {
		if strings.Contains(rendered, "Bead: demo-g1 is not in the tracker") {
			t.Fatalf("%s: tracker reports demo-g1 as %q, Flow reports it missing", name, b.BeadIDs["demo-g1"])
		}
	}
}

func commitAndProjectFlow(t *testing.T, in board.Input) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, id, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	state, err = store.CommitState(context.Background(), board.Acquisition{ProjectID: state.ProjectID, Input: in})
	if err != nil {
		t.Fatal(err)
	}
	return flowTextOf(t, state.Project(board.DefaultConfig(), in.Now, "test"))
}
