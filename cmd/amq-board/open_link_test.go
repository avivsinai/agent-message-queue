package main

import (
	"context"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

type ownerOpenPinnedRunner struct {
	dir  string
	argv []string
}

func (r *ownerOpenPinnedRunner) Run(_ context.Context, dir string, argv []string) ([]byte, error) {
	r.dir, r.argv = dir, argv
	return []byte(`{"coverage":{"complete":true},"requests":[]}`), nil
}

func (r *ownerOpenPinnedRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

// Review finding: the owner-list lookup must use the board's pinned runner and project.
func TestWireOwnerActionsUsesPinnedOwnerList(t *testing.T) {
	runner := &ownerOpenPinnedRunner{}
	live := &board.Live{}
	wireOwnerActions(t.Context(), live, board.Store{}, board.Env{Dir: "/pinned/project", Run: runner})
	if live.OwnerOpen == nil {
		t.Fatal("OwnerOpen is not wired")
	}
	if _, err := live.OwnerOpen(t.Context()); err != nil {
		t.Fatal(err)
	}
	if runner.dir != "/pinned/project" || len(runner.argv) != 3 || runner.argv[0] != "owner" || runner.argv[1] != "list" || runner.argv[2] != "--json" {
		t.Fatalf("owner list ran in %q with argv %v", runner.dir, runner.argv)
	}
}
