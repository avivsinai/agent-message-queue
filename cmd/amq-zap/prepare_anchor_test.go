package main

import (
	"context"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

func TestResolveRepositoryAnchorRequiresDeclaredCheckout(t *testing.T) {
	root := t.TempDir()
	_, _, err := resolveRepositoryAnchor(context.Background(), root, planRepository{ID: "app", Worktrees: []string{"fresh"}})
	if err == nil || !strings.Contains(err.Error(), "repositories[app].anchor") {
		t.Fatalf("missing anchor error = %v", err)
	}
}

func TestZapPortablePathsCollideIncludesCaseAndAncestry(t *testing.T) {
	for _, pair := range [][2]string{{"Trees/App", "trees/app"}, {"a", "A/b"}, {"e\u0301", "\u00e9"}} {
		if !workspace.ZapPortablePathsCollide(pair[0], pair[1]) {
			t.Fatalf("collision missed for %q and %q", pair[0], pair[1])
		}
	}
	if workspace.ZapPortablePathsCollide("a/b", "a/c") {
		t.Fatal("distinct paths reported as a collision")
	}
}
