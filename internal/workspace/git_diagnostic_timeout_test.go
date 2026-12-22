//go:build darwin || linux

package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gitDiagnosticShimRepo creates a real repository plus a git shim that delays
// every invocation. The shim lives outside the repository so the
// project-contained executable refusal does not fire, and the repository is
// built with the real git before the shim is on PATH.
func gitDiagnosticShimRepo(t *testing.T, delaySeconds string) string {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	// Build the repository with the real git before the shim is on PATH.
	setup := exec.Command("git", "-C", root, "init", "repo")
	if out, err := setup.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	commit := exec.Command("git", "-C", repo, "commit", "--allow-empty", "-m", "init")
	setupEnv := append(StableGitEnvironment(os.Environ()),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	commit.Env = setupEnv
	if out, err := commit.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, out)
	}
	shimDir := filepath.Join(root, "shim")
	if err := os.MkdirAll(shimDir, 0o700); err != nil {
		t.Fatal(err)
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("real git not found: %v", err)
	}
	shim := "#!/bin/sh\nsleep " + delaySeconds + "\nexec " + realGit + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(shimDir, "git"), []byte(shim), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return repo
}

// TestListTypesAGitTimeoutInsteadOfUnreadableState is the regression for the
// observed CI defect (bead agent-message-queue-7uze): a Git spawn killed by
// its diagnostic budget must report a typed timeout, not
// worktree_identity_unreadable — a killed child is a budget fact, not
// evidence that repository state is unreadable.
func TestListTypesAGitTimeoutInsteadOfUnreadableState(t *testing.T) {
	repo := gitDiagnosticShimRepo(t, "3")
	_, err := List(repo)
	if err == nil {
		t.Fatal("List with an over-budget git spawn must fail")
	}
	if ErrorCode(err) != "worktree_git_timeout" {
		t.Fatalf("timeout typed as %q (err = %v), want worktree_git_timeout", ErrorCode(err), err)
	}
	if strings.Contains(err.Error(), "worktree_identity_unreadable") {
		t.Fatalf("timeout typed as unreadable repository state: %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout error must satisfy errors.Is(err, context.DeadlineExceeded): %v", err)
	}
}

// TestPrepareKeepsCallerCancellation is the regression for the review
// findings on f5e8da0bd and 89a2c523c: a caller's cancellation must survive
// the public wrapper untouched — errors.Is(err, context.Canceled) holds, and
// no wrapper types it as unreadable state or a budget timeout.
func TestPrepareKeepsCallerCancellation(t *testing.T) {
	repo := gitDiagnosticShimRepo(t, "0")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Prepare(ctx, repo, &WorktreeDeclaration{Path: ".worktrees/coder", Base: "HEAD"})
	if err == nil {
		t.Fatal("a canceled context must fail the public call")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation must satisfy errors.Is(err, context.Canceled): %v", err)
	}
	if code := ErrorCode(err); code == "worktree_identity_unreadable" || code == "worktree_git_timeout" {
		t.Fatalf("cancellation typed as %q: %v", code, err)
	}
}

// Regression for PR #2827 r6 finding D: when a Git wrapper exits 0 while a
// background child keeps the output pipe open past WaitDelay, the runner must
// keep the command's output and nil error instead of returning ErrWaitDelay.
func TestRunWorktreeGitIgnoresWaitDelayOnCleanExit(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	shimDir := filepath.Join(root, "shim")
	if err := os.MkdirAll(shimDir, 0o700); err != nil {
		t.Fatal(err)
	}
	shim := "#!/bin/sh\nprintf 'result\\n'\n(sleep 2) &\nexit 0\n"
	if err := os.WriteFile(filepath.Join(shimDir, "git"), []byte(shim), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := runNativeWorktreeGit(ctx, repo, gitWorkspaceConfig, false, "status")
	if err != nil {
		t.Fatalf("clean exit with lingering child failed: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "result" {
		t.Fatalf("output = %q, want %q", got, "result")
	}
}
