package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Regression test for bead 1x6s (PR #2295): the worktree audit must not pay
// per-worktree git costs. It must not run `rev-parse HEAD` per worktree (HEAD
// comes from the single `worktree list --porcelain`), must not run
// `status --porcelain` on worktrees that cannot be removed (primary, unmerged,
// locked), and must read the filter config a bounded number of times rather
// than once per git invocation. When extensions.worktreeConfig is enabled a
// worktree-local filter driver must still not execute during `status`.
func TestAuditWorktreesBoundsGitCallsAndContainsWorktreeFilters(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX git shim")
	}
	tmp := t.TempDir()
	if real, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = real
	}
	runGit := newAuditTestGit(t)
	origin := filepath.Join(tmp, "origin.git")
	repo := filepath.Join(tmp, "repo")
	wtMerged := filepath.Join(tmp, "wt-merged")
	wtUnmerged := filepath.Join(tmp, "wt-unmerged")
	wtLocked := filepath.Join(tmp, "wt-locked")

	runGit(tmp, "init", "--bare", "-b", "main", origin)
	runGit(tmp, "clone", origin, repo)
	writeWorktreeExecutable(t, filepath.Join(repo, "README.md"), "hello\n")
	runGit(repo, "add", "README.md")
	runGit(repo, "commit", "-m", "initial")
	runGit(repo, "push", "-u", "origin", "main")
	runGit(repo, "remote", "set-head", "origin", "main")
	runGit(repo, "worktree", "add", "--detach", wtMerged, "origin/main")
	runGit(repo, "worktree", "add", "-b", "feature/unmerged", wtUnmerged, "origin/main")
	writeWorktreeExecutable(t, filepath.Join(wtUnmerged, "change.txt"), "ahead\n")
	runGit(wtUnmerged, "add", "change.txt")
	runGit(wtUnmerged, "commit", "-m", "unmerged work")
	runGit(repo, "worktree", "add", "--detach", wtLocked, "origin/main")
	runGit(repo, "worktree", "lock", wtLocked)

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("locate real git: %v", err)
	}
	type auditFixture struct {
		tmp        string
		repo       string
		wtMerged   string
		wtUnmerged string
		wtLocked   string
		logPath    string
		runGit     func(string, ...string)
	}
	newFixture := func(t *testing.T) auditFixture {
		t.Helper()
		fixture := auditFixture{tmp: t.TempDir(), runGit: newAuditTestGit(t)}
		for _, path := range []string{repo, wtMerged, wtUnmerged, wtLocked} {
			copyAuditTestTree(t, path, filepath.Join(fixture.tmp, filepath.Base(path)))
		}
		fixture.repo = filepath.Join(fixture.tmp, "repo")
		fixture.wtMerged = filepath.Join(fixture.tmp, "wt-merged")
		fixture.wtUnmerged = filepath.Join(fixture.tmp, "wt-unmerged")
		fixture.wtLocked = filepath.Join(fixture.tmp, "wt-locked")
		fixture.logPath = filepath.Join(fixture.tmp, "git-calls.log")
		shimDir := filepath.Join(fixture.tmp, "shim")
		if err := os.MkdirAll(shimDir, 0o700); err != nil {
			t.Fatal(err)
		}
		shim := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + quoteWorktreeTestShell(fixture.logPath) + "\nexec " + quoteWorktreeTestShell(realGit) + " \"$@\"\n"
		writeWorktreeExecutable(t, filepath.Join(shimDir, "git"), shim)
		if err := os.Chmod(filepath.Join(shimDir, "git"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		return fixture
	}

	t.Run("bounded calls", func(t *testing.T) {
		t.Parallel()
		fixture := newFixture(t)
		audit, err := AuditWorktrees(context.Background(), fixture.repo)
		if err != nil {
			t.Fatalf("AuditWorktrees: %v", err)
		}
		calls := readGitCalls(t, fixture.logPath)
		for _, call := range calls {
			if strings.Contains(call, "rev-parse HEAD") {
				t.Fatalf("audit ran per-worktree rev-parse HEAD: %q", call)
			}
			if strings.Contains(call, "--porcelain") &&
				(strings.Contains(call, fixture.wtUnmerged) || strings.Contains(call, fixture.wtLocked)) {
				t.Fatalf("audit ran status on a non-removable worktree: %q", call)
			}
		}
		if got := countCallsContaining(calls, "--get-regexp"); got > 2 {
			t.Fatalf("filter config read %d times, want bounded (<=2)", got)
		}
		assertRemovable(t, audit, fixture.wtMerged, true)
		assertRemovable(t, audit, fixture.wtUnmerged, false)
		assertRemovable(t, audit, fixture.wtLocked, false)
	})

	t.Run("worktree filter containment", func(t *testing.T) {
		t.Parallel()
		fixture := newFixture(t)
		fixture.runGit(fixture.repo, "config", "extensions.worktreeConfig", "true")
		marker := filepath.Join(fixture.tmp, "worktree-filter-ran")
		filterScript := filepath.Join(fixture.tmp, "filter.sh")
		writeWorktreeExecutable(t, filterScript, "#!/bin/sh\nprintf ran > "+quoteWorktreeTestShell(marker)+"\ncat\n")
		if err := os.Chmod(filterScript, 0o700); err != nil {
			t.Fatal(err)
		}
		worktreeGitDir := gitDirForWorktree(t, fixture.wtMerged)
		writeWorktreeExecutable(t, filepath.Join(worktreeGitDir, "config.worktree"),
			"[filter \"evil\"]\n\tclean = "+filterScript+" "+quoteWorktreeTestShell(marker)+"\n\tsmudge = "+filterScript+" "+quoteWorktreeTestShell(marker)+"\n\trequired = true\n")
		writeWorktreeExecutable(t, filepath.Join(fixture.wtMerged, ".gitattributes"), "* filter=evil\n")
		if _, err := AuditWorktrees(context.Background(), fixture.repo); err != nil {
			t.Fatalf("AuditWorktrees(worktreeConfig): %v", err)
		}
		if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
			t.Fatal("audit executed a worktree-local filter driver during status")
		}
	})
}

func newAuditTestGit(t *testing.T) func(string, ...string) {
	t.Helper()
	env := append(os.Environ(),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
	return func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
	}
}

func copyAuditTestTree(t *testing.T, source, destination string) {
	t.Helper()
	if err := filepath.Walk(source, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	}); err != nil {
		t.Fatalf("copy audit fixture: %v", err)
	}
}

func assertRemovable(t *testing.T, audit WorktreeAudit, path string, want bool) {
	t.Helper()
	for _, entry := range audit.Worktrees {
		if entry.Path == path {
			if entry.Removable() != want {
				t.Fatalf("worktree %s removable = %v, want %v (entry %+v)", path, entry.Removable(), want, entry)
			}
			return
		}
	}
	t.Fatalf("audit omitted worktree %s", path)
}

func readGitCalls(t *testing.T, logPath string) []string {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			calls = append(calls, line)
		}
	}
	return calls
}

func countCallsContaining(calls []string, sub string) int {
	n := 0
	for _, call := range calls {
		if strings.Contains(call, sub) {
			n++
		}
	}
	return n
}

func gitDirForWorktree(t *testing.T, worktree string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(worktree, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(strings.TrimSpace(string(data)), "gitdir: ")
}
