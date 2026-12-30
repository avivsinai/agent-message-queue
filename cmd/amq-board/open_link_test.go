package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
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

// Review finding: the owner-list lookup must invoke amq through the board's pinned runner and project.
func TestWireOwnerActionsUsesPinnedOwnerList(t *testing.T) {
	t.Run("pinned runner", func(t *testing.T) {
		runner := &ownerOpenPinnedRunner{}
		live := &board.Live{}
		wireOwnerActions(t.Context(), live, board.Store{}, board.Env{Dir: "/pinned/project", Run: runner})
		if live.OwnerOpen == nil {
			t.Fatal("OwnerOpen is not wired")
		}
		if _, err := live.OwnerOpen(t.Context()); err != nil {
			t.Fatal(err)
		}
		if runner.dir != "/pinned/project" || len(runner.argv) != 4 || runner.argv[0] != "amq" || runner.argv[1] != "owner" || runner.argv[2] != "list" || runner.argv[3] != "--json" {
			t.Fatalf("owner list ran in %q with argv %v", runner.dir, runner.argv)
		}
	})
	t.Run("production exec runner", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("shell fixture")
		}
		dir := t.TempDir()
		marker := filepath.Join(dir, "argv")
		exe := filepath.Join(dir, "amq")
		script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > " + shellQuote(marker) + "\nprintf '%s\\n' '{\"coverage\":{\"complete\":true},\"requests\":[]}'\n"
		if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		live := &board.Live{}
		wireOwnerActions(t.Context(), live, board.Store{}, board.Env{Dir: dir, Run: execRunner{amqExe: exe}})
		if _, err := live.OwnerOpen(t.Context()); err != nil {
			t.Fatalf("production owner list: %v", err)
		}
		argv, err := os.ReadFile(marker)
		if err != nil {
			t.Fatal(err)
		}
		if string(argv) != "owner list --json\n" {
			t.Fatalf("amq received argv %q", argv)
		}
	})
}
