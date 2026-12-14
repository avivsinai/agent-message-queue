package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

func TestVerifyReturnedWorktreeSetAcceptsEqualSets(t *testing.T) {
	workspace := t.TempDir()
	retained := []zaptx.Artifact{{RepoID: "app", Worktrees: []zaptx.WorktreeBinding{{Path: "trees/a"}, {Path: "trees/b"}}}}
	incoming := []zaptx.Artifact{{RepoID: "app", Worktrees: []zaptx.WorktreeBinding{{Path: "trees/b"}, {Path: "trees/a"}}}}
	if err := verifyReturnedWorktreeSet(workspace, retained, incoming); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyReturnedWorktreeSetRefusesOmittedParkedPath(t *testing.T) {
	workspace := t.TempDir()
	retained := []zaptx.Artifact{{RepoID: "app", Worktrees: []zaptx.WorktreeBinding{{Path: "trees/a"}, {Path: "trees/b"}}}}
	incoming := []zaptx.Artifact{{RepoID: "app", Worktrees: []zaptx.WorktreeBinding{{Path: "trees/a"}, {Path: "trees/c"}}}}
	err := verifyReturnedWorktreeSet(workspace, retained, incoming)
	if err == nil || !strings.Contains(err.Error(), "UNSUPPORTED_LAYOUT") || !strings.Contains(err.Error(), "missing app/"+filepath.Join(workspace, "trees/b")) || !strings.Contains(err.Error(), "added app/"+filepath.Join(workspace, "trees/c")) {
		t.Fatalf("return layout error = %v", err)
	}
}
