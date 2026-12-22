package zapworktree

import (
	"path/filepath"
	"testing"
)

// Planning a dirty worktree must not refresh the index or create objects
// or refs. Export tests exercise the writing codec, not this inspection.
func TestZapPlanReportsChangesWithoutWritingGitState(t *testing.T) {
	repo := zapInitRepo(t)
	zapWrite(t, filepath.Join(repo, "tracked.txt"), "staged\n", 0o644)
	zapGit(t, repo, "add", "tracked.txt")
	zapWrite(t, filepath.Join(repo, "local.txt"), "untracked\n", 0o644)
	head := zapHeadOID(t, repo)
	state := func() [3]string {
		return [3]string{
			zapRead(t, filepath.Join(zapGitDir(t, repo), "index")),
			zapGit(t, repo, "for-each-ref"),
			zapGit(t, repo, "count-objects", "-v"),
		}
	}
	before := state()
	got, err := ZapPlanWorktrees(t.Context(), repo, []string{repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Head != head || got[0].Branch != "main" || got[0].Changed != 2 {
		t.Fatalf("plan = %+v", got)
	}
	if state() != before {
		t.Fatal("plan changed the index, refs or object database")
	}
}
