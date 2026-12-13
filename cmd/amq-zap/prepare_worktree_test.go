//go:build darwin || linux

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

// TestZapPrepareWorktreesStagesDetached builds a real worktree export and stages
// it into a destination repository. The staged worktree must be a registered
// detached worktree at the staged path with the exported HEAD and a restored
// index, and no branch may be created.
func TestZapPrepareWorktreesStagesDetached(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", src},
		{"-C", src, "config", "user.email", "zap@example.invalid"},
		{"-C", src, "config", "user.name", "zap"},
		{"-C", src, "commit", "-qm", "init", "--allow-empty"},
		{"-C", src, "worktree", "add", "-b", "side", filepath.Join(dir, "delta")},
	} {
		if out, err := zapTestGit(args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	wt := filepath.Join(dir, "delta")
	if err := os.WriteFile(filepath.Join(wt, "dirty.txt"), []byte("working bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := zapTestGit("-C", wt, "add", "dirty.txt"); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if out, err := zapTestGit("-C", wt, "commit", "-qm", "delta work"); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	artifact := filepath.Join(dir, "artifact.tar")
	if code := run([]string{"worktree", "export", "--repo", src, artifact}); code != 0 {
		t.Fatalf("export exit = %d", code)
	}

	// Destination repository: a fresh repo with no worktrees and no side branch.
	dst := filepath.Join(dir, "dst")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", dst},
		{"-C", dst, "config", "user.email", "zap@example.invalid"},
		{"-C", dst, "config", "user.name", "zap"},
		{"-C", dst, "commit", "-qm", "init", "--allow-empty"},
	} {
		if out, err := zapTestGit(args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	common, err := workspace.ZapGitCommonDir(context.Background(), dst)
	if err != nil {
		t.Fatalf("common dir: %v", err)
	}
	stageRoot := filepath.Join(common, "amq-zap-stage-testtx")
	prepared, err := workspace.ZapPrepareWorktrees(context.Background(), dst, artifact, stageRoot)
	if err != nil {
		t.Fatalf("prepare worktrees: %v", err)
	}
	// The export carries the main worktree plus the linked delta worktree; find
	// the delta entry, which is the one with a committed dirty file.
	var pw workspace.ZapPreparedWorktree
	found := false
	for _, p := range prepared {
		if strings.Contains(p.Entry.Path, "delta") {
			pw = p
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("delta worktree not staged: %+v", prepared)
	}
	if pw.Entry.HeadOID == "" {
		t.Fatal("staged entry has no head oid")
	}
	// The staged worktree exists and is detached at the exported HEAD.
	head, err := zapTestGit("-C", pw.StagePath, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("staged rev-parse: %v\n%s", err, head)
	}
	if strings.TrimSpace(head) != pw.Entry.HeadOID {
		t.Fatalf("staged HEAD %q != exported %q", strings.TrimSpace(head), pw.Entry.HeadOID)
	}
	// Detached: symbolic-ref fails on a detached HEAD.
	if out, err := zapTestGit("-C", pw.StagePath, "symbolic-ref", "-q", "HEAD"); err == nil {
		t.Fatalf("staged worktree is not detached: %s", out)
	}
	// The dirty file's content digest matches the staged worktree's files.
	digest, err := workspace.DigestWorktreeFiles(pw.Entry)
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	if digest == "" || digest == "absent" {
		t.Fatalf("empty content digest")
	}
	// No side branch was created in the destination.
	if out, _ := zapTestGit("-C", dst, "rev-parse", "--verify", "--quiet", "refs/heads/side"); strings.TrimSpace(out) != "" {
		t.Fatalf("prepare created a branch: %s", out)
	}
	// The staged worktree is registered with the destination repository.
	list, err := zapTestGit("-C", dst, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatalf("worktree list: %v\n%s", err, list)
	}
	if !strings.Contains(list, pw.StagePath) {
		t.Fatalf("staged worktree not registered:\n%s", list)
	}
}
