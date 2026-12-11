package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestGitPathsPreserveTrailingSpaces(t *testing.T) {
	tmp := t.TempDir()
	if real, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = real
	}
	repo := filepath.Join(tmp, "repo")
	plain := filepath.Join(tmp, "wt")
	spaced := plain + " "
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	run(repo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(repo, "add", "README.md")
	run(repo, "commit", "-m", "initial")
	run(repo, "worktree", "add", "--detach", plain, "HEAD")
	run(repo, "worktree", "add", "--detach", spaced, "HEAD")

	paths, err := List(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 3 || !slices.Contains(paths, plain) || !slices.Contains(paths, spaced) {
		t.Fatalf("List() = %q, want distinct %q and %q", paths, plain, spaced)
	}
	top, err := TopLevel(spaced)
	if err != nil {
		t.Fatal(err)
	}
	if top != spaced {
		t.Fatalf("TopLevel() = %q, want exact %q", top, spaced)
	}
}
