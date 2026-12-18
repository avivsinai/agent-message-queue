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

// TestCanceledContextIsNotTypedAsTimeout is the regression for the
// review finding on f5e8da0bd: a caller's cancellation must stay itself so
// errors.Is(err, context.Canceled) holds, and must never be typed
// worktree_git_timeout — only an expired budget is a timeout.
func TestCanceledContextIsNotTypedAsTimeout(t *testing.T) {
	repo := gitDiagnosticShimRepo(t, "0")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := runNativeWorktreeGit(ctx, repo, gitWorkspaceConfig, false, "-C", repo, "status", "--porcelain")
	if err == nil {
		t.Fatal("a canceled context must fail the git call")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation must satisfy errors.Is(err, context.Canceled): %v", err)
	}
	if ErrorCode(err) == "worktree_git_timeout" {
		t.Fatalf("cancellation typed as a budget timeout: %v", err)
	}
}
