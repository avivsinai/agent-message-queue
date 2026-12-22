package testenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// GitRepo runs a test-owned Git command in an isolated fixture checkout.
type GitRepo struct {
	command func(...string) *exec.Cmd
	Dir     string
	Env     []string
}

func (r GitRepo) At(dir string) GitRepo {
	r.Dir = dir
	return r
}

func (r GitRepo) Run(t *testing.T, args ...string) string {
	t.Helper()
	cmd := r.command(args...)
	cmd.Dir = r.Dir
	cmd.Env = r.Env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func NewGitRepo(t *testing.T, dir string, env []string, command func(...string) *exec.Cmd) GitRepo {
	t.Helper()
	home := t.TempDir()
	env = append(env, "HOME="+home,
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid",
		"GIT_AUTHOR_DATE=2024-01-02T03:04:05Z", "GIT_COMMITTER_DATE=2024-01-02T03:04:05Z")
	cmd := command("init", "--quiet", "--initial-branch=main", dir)
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	repo := GitRepo{Dir: dir, Env: env, command: command}
	if err := os.WriteFile(filepath.Join(dir, "task.txt"), []byte("initial\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.Run(t, "add", "task.txt")
	repo.Run(t, "commit", "--quiet", "-m", "initial")
	return repo
}
