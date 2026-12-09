package workspace

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestWorktreeCreateThenReusePreservesSeatWork(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	// Review found that a valid dotted filter name prevented ordinary worktree creation.
	repo.Run(t, "config", "filter.example.text.required", "false")
	repo.Run(t, "update-ref", "refs/remotes/origin/main", "HEAD")
	repo.Run(t, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	declared := &WorktreeDeclaration{Path: ".worktrees/coder"}
	path := filepath.Join(repo.Dir, ".worktrees", "coder")
	ctx := context.Background()

	prepared, err := Prepare(ctx, repo.Dir, declared)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Action != WorktreeCreate || prepared.BaseRef != "refs/remotes/origin/main" || prepared.BaseCommitUTC.IsZero() || prepared.GitIgnored {
		t.Fatalf("create preview = %+v", prepared)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("read-only inspection created %s", path)
	}
	appled, err := Verify(ctx, repo.Dir, declared, prepared)
	if err != nil {
		t.Fatal(err)
	}
	if appled.Facts == nil || appled.Facts.Dirty {
		t.Fatalf("created worktree facts = %+v", appled.Facts)
	}
	if data, err := os.ReadFile(filepath.Join(path, "task.txt")); err != nil || string(data) != "initial\n" {
		t.Fatalf("created worktree checkout = %q, %v", data, err)
	}

	worktree := repo.At(path)
	worktree.Run(t, "switch", "--quiet", "-c", "seat/task")
	if err := os.WriteFile(filepath.Join(path, "task.txt"), []byte("committed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	worktree.Run(t, "add", "task.txt")
	worktree.Run(t, "commit", "--quiet", "-m", "seat progress")
	if err := os.WriteFile(filepath.Join(path, "unfinished.txt"), []byte("keep this\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	reused, err := Prepare(ctx, repo.Dir, declared)
	if err != nil {
		t.Fatalf("normal branch and dirty worktree must be reusable: %v", err)
	}
	if reused.Action != WorktreeReuse || reused.Facts == nil || !reused.Facts.Dirty || reused.Facts.Branch != "refs/heads/seat/task" || reused.Facts.Commit == prepared.BaseCommit {
		t.Fatalf("reuse facts = %+v", reused)
	}
	if _, err := Verify(ctx, repo.Dir, declared, reused); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(path, "unfinished.txt")); err != nil || string(data) != "keep this\n" {
		t.Fatalf("seat work changed during reuse: %q, %v", data, err)
	}
	wantDate := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	if !prepared.BaseCommitUTC.Equal(wantDate) {
		t.Fatalf("base date = %s, want %s", prepared.BaseCommitUTC, wantDate)
	}
}

func TestWorktreeRefusesProjectContainedGit(t *testing.T) {
	root := t.TempDir()
	repo := newWorktreeTestRepo(t, filepath.Join(root, "repo"))
	marker := filepath.Join(root, "project-git-ran")
	executable := filepath.Join(repo.Dir, "git")
	script := "#!/bin/sh\nprintf ran > " + marker + "\n"
	if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", repo.Dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err := Prepare(context.Background(), repo.Dir, &WorktreeDeclaration{Path: ".worktrees/coder"})
	if ErrorCode(err) != "worktree_executable_contained" {
		t.Fatalf("project-contained git error = %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("project-contained git executable ran")
	}
}

func TestWorktreeRefusesOutsideAndForeignPaths(t *testing.T) {
	projectRoot := t.TempDir()
	repo := newWorktreeTestRepo(t, filepath.Join(projectRoot, "repo"))
	if _, err := Prepare(context.Background(), repo.Dir, &WorktreeDeclaration{Path: "../outside"}); ErrorCode(err) != "worktree_outside_project" {
		t.Fatalf("outside path code = %q", ErrorCode(err))
	}
	foreign := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "other"))
	path := filepath.Join(repo.Dir, ".worktrees", "foreign")
	foreign.Run(t, "worktree", "add", "--detach", path, "HEAD")
	if _, err := Prepare(context.Background(), repo.Dir, &WorktreeDeclaration{Path: ".worktrees/foreign"}); ErrorCode(err) != "worktree_foreign_path" {
		t.Fatalf("foreign path code = %q", ErrorCode(err))
	}
}
func TestWorktreeCreationRechecksMovedBase(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	declared := &WorktreeDeclaration{Path: ".worktrees/coder", Base: "HEAD"}
	prepared, err := Prepare(context.Background(), repo.Dir, declared)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo.Dir, "next.txt"), []byte("next\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.Run(t, "add", "next.txt")
	repo.Run(t, "commit", "--quiet", "-m", "advance base")
	path := filepath.Join(repo.Dir, ".worktrees", "coder")
	_, err = Verify(context.Background(), repo.Dir, declared, prepared)
	if ErrorCode(err) != "worktree_base_changed" {
		t.Fatalf("moved base was accepted: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("refusal created a worktree: %v", err)
	}
}

func TestWorktreeCreatedTreeMatchesPreparedCommit(t *testing.T) {
	repo := newWorktreeTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	declared := &WorktreeDeclaration{Path: ".worktrees/coder"}
	prepared, err := Prepare(context.Background(), repo.Dir, declared)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo.Dir, ".worktrees", "coder")
	repo.Run(t, "switch", "--quiet", "-c", "other-progress")
	if err := os.WriteFile(filepath.Join(repo.Dir, "progress.txt"), []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.Run(t, "add", "progress.txt")
	repo.Run(t, "commit", "--quiet", "-m", "owner progress")
	repo.Run(t, "worktree", "add", path, "HEAD")
	_, err = Verify(context.Background(), repo.Dir, declared, prepared)
	if err == nil || ErrorCode(err) != "worktree_base_changed" {
		t.Fatalf("created tree at another commit was accepted: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(path, "progress.txt")); err != nil || !bytes.Equal(data, []byte("keep\n")) {
		t.Fatalf("refusal changed owner work: %q, %v", data, err)
	}
}

func newWorktreeTestRepo(t *testing.T, dir string) testenv.GitRepo {
	t.Helper()
	return testenv.NewGitRepo(t, dir, StableGitEnvironment(os.Environ()), func(args ...string) *exec.Cmd {
		return exec.Command("git", args...)
	})
}
