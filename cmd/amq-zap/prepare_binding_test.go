package main

import (
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

func TestBindWorktreeDestinationsUsesCommittedScope(t *testing.T) {
	scope := planScope{Repositories: []planRepository{{ID: "app", Worktrees: []string{".", "delta"}}}}
	artifacts := []zaptx.Artifact{{RepoID: "app", Worktrees: []zaptx.WorktreeBinding{{EntryID: "111111111111", Path: "."}, {EntryID: "222222222222", Path: "delta"}}}}
	bound, err := bindWorktreeDestinations("/workspace", scope, artifacts)
	if err != nil {
		t.Fatal(err)
	}
	if len(bound) != 1 || bound[0].Entries[1].Target != "/workspace/delta" {
		t.Fatalf("bound = %+v", bound)
	}
	artifacts[0].Worktrees[1].Path = "source-only"
	if _, err := bindWorktreeDestinations("/workspace", scope, artifacts); err == nil || !strings.Contains(err.Error(), "UNSUPPORTED_LAYOUT") {
		t.Fatalf("divergent path error = %v", err)
	}
}
