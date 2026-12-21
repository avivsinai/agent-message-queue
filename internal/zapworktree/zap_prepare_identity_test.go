//go:build darwin || linux

package zapworktree

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareInspectsStagedIndexAgainstSealedTree(t *testing.T) {
	repo := zapInitRepo(t)
	worktree := zapAddWorktree(t, repo, "linked")
	zapWrite(t, filepath.Join(worktree, "pending"), "new\n", 0o644)
	zapGit(t, worktree, "-C", worktree, "add", "pending")
	manifest, err := ZapWorktreeExport(t.Context(), repo, []string{worktree}, filepath.Join(t.TempDir(), "snapshot.tar"))
	if err != nil {
		t.Fatal(err)
	}
	_, index, err := ZapInspectWorktreeAgainst(t.Context(), worktree, manifest.Worktrees[0].IndexTree, manifest.Worktrees[0].IndexTree)
	if err != nil || index != manifest.Worktrees[0].IndexTree {
		t.Fatalf("index %q, want %q: %v", index, manifest.Worktrees[0].IndexTree, err)
	}
}

func TestPrepareSyncDoesNotFollowDanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("missing", filepath.Join(dir, "dangling")); err != nil {
		t.Fatal(err)
	}
	if err := ZapSyncTree(dir); err != nil {
		t.Fatal(err)
	}
}
