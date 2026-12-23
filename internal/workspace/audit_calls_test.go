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
	origin := filepath.Join(tmp, "origin.git")
	repo := newWorktreeTestRepo(t, filepath.Join(tmp, "repo"))
	wtMerged := filepath.Join(tmp, "wt-merged")
	wtUnmerged := filepath.Join(tmp, "wt-unmerged")
	wtLocked := filepath.Join(tmp, "wt-locked")

	cmd := exec.Command("git", "clone", "--quiet", "--bare", repo.Dir, origin)
	cmd.Env = StableGitEnvironment(os.Environ())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bare origin: %v %s", err, out)
	}
	repo.Run(t, "remote", "add", "origin", origin)
	repo.Run(t, "push", "--quiet", "--set-upstream", "origin", "main")
	repo.Run(t, "remote", "set-head", "origin", "main")
	repo.Run(t, "worktree", "add", "--detach", wtMerged, "origin/main")
	repo.Run(t, "worktree", "add", "-b", "feature/unmerged", wtUnmerged, "origin/main")
	if err := os.WriteFile(filepath.Join(wtUnmerged, "change.txt"), []byte("ahead\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.At(wtUnmerged).Run(t, "add", "change.txt")
	repo.At(wtUnmerged).Run(t, "commit", "--quiet", "-m", "unmerged work")
	repo.Run(t, "worktree", "add", "--detach", wtLocked, "origin/main")
	repo.Run(t, "worktree", "lock", wtLocked)

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("locate real git: %v", err)
	}
	type auditFixture struct {
		tmp      string
		repo     string
		wtMerged string
		logPath  string
		config   func(...string)
	}
	newFixture := func(t *testing.T) auditFixture {
		t.Helper()
		fixture := auditFixture{
			tmp:      t.TempDir(),
			repo:     repo.Dir,
			wtMerged: wtMerged,
			logPath:  filepath.Join(t.TempDir(), "git-calls.log"),
			config:   func(args ...string) { repo.Run(t, append([]string{"config"}, args...)...) },
		}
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
				(strings.Contains(call, wtUnmerged) || strings.Contains(call, wtLocked)) {
				t.Fatalf("audit ran status on a non-removable worktree: %q", call)
			}
		}
		if got := countCallsContaining(calls, "--get-regexp"); got > 2 {
			t.Fatalf("filter config read %d times, want bounded (<=2)", got)
		}
		assertRemovable(t, audit, fixture.wtMerged, true)
		assertRemovable(t, audit, wtUnmerged, false)
		assertRemovable(t, audit, wtLocked, false)
	})

	t.Run("worktree filter containment", func(t *testing.T) {
		fixture := newFixture(t)
		marker := filepath.Join(fixture.tmp, "worktree-filter-ran")
		filterScript := filepath.Join(fixture.tmp, "filter.sh")
		writeWorktreeExecutable(t, filterScript, "#!/bin/sh\nprintf ran > "+quoteWorktreeTestShell(marker)+"\ncat\n")
		if err := os.Chmod(filterScript, 0o700); err != nil {
			t.Fatal(err)
		}
		fixture.config("extensions.worktreeConfig", "true")
		worktreeGitDir := gitDirForWorktree(t, fixture.wtMerged)
		fixture.config("--file", filepath.Join(worktreeGitDir, "config.worktree"), "filter.evil.clean", filterScript)
		fixture.config("--file", filepath.Join(worktreeGitDir, "config.worktree"), "filter.evil.smudge", filterScript)
		fixture.config("--file", filepath.Join(worktreeGitDir, "config.worktree"), "filter.evil.required", "true")
		writeWorktreeExecutable(t, filepath.Join(fixture.wtMerged, ".gitattributes"), "* filter=evil\n")
		if _, err := AuditWorktrees(context.Background(), fixture.repo); err != nil {
			t.Fatalf("AuditWorktrees(worktreeConfig): %v", err)
		}
		if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
			t.Fatal("audit executed a worktree-local filter driver during status")
		}
	})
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
