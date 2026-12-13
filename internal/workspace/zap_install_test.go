package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

func TestZapInstallWorktreesMovesPreparedWorktree(t *testing.T) {
	repo := zapInitRepo(t)
	target := zapAddWorktree(t, repo, "target")
	tx := strings.Repeat("1", 32)
	stage := filepath.Join(filepath.Dir(repo), "amq-zap-stage-"+tx, "incoming")
	if err := os.MkdirAll(filepath.Dir(stage), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", repo, "worktree", "add", "--detach", stage, "HEAD")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("stage worktree: %v: %s", err, out)
	}
	zapWrite(t, filepath.Join(stage, "prepared.txt"), "prepared\n", 0o644)
	for _, args := range [][]string{{"add", "prepared.txt"}, {"commit", "-m", "prepared"}} {
		cmd := exec.Command("git", append([]string{"-C", stage}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("stage %v: %v: %s", args, err, out)
		}
	}
	displaced := filepath.Join(filepath.Dir(repo), "amq-zap-displaced-"+tx, "parked")
	if err := os.MkdirAll(filepath.Dir(displaced), 0o755); err != nil {
		t.Fatal(err)
	}
	stageEntry, err := zapSnapshotWorktree(context.Background(), repo, stage, tx)
	if err != nil {
		t.Fatal(err)
	}
	stageContent, err := DigestWorktreeFiles(*stageEntry)
	if err != nil {
		t.Fatal(err)
	}
	targetEntry, err := zapSnapshotWorktree(context.Background(), repo, target, tx)
	if err != nil {
		t.Fatal(err)
	}
	targetContent, err := DigestWorktreeFiles(*targetEntry)
	if err != nil {
		t.Fatal(err)
	}
	admin := zapWorktreeGitDir(target)
	if err != nil {
		t.Fatal(err)
	}
	headRaw, err := exec.Command("git", "-C", stage, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(string(headRaw))
	oldRaw, err := exec.Command("git", "-C", target, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	oldHead := strings.TrimSpace(string(oldRaw))
	plan := zaptx.PlanWorktree{
		Target: target, Stage: stage, Displaced: displaced,
		CommonDir: filepath.Join(repo, ".git"), FinalCommonDir: filepath.Join(repo, ".git"), AdminDir: admin, FinalAdminDir: zapWorktreeGitDir(stage),
		Branch: "wt-target", BranchOld: oldHead, Head: head,
		PriorContentDigest: targetContent, PriorIndexDigest: targetEntry.IndexTree,
		FinalContentDigest: stageContent, FinalIndexDigest: stageEntry.IndexTree,
	}
	if err := InstallWorktrees(context.Background(), []zaptx.PlanWorktree{plan}); err != nil {
		t.Fatal(err)
	}
	if got := zapRead(t, filepath.Join(target, "prepared.txt")); got != "prepared\n" {
		t.Fatalf("prepared content = %q", got)
	}
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatalf("stage still exists: %v", err)
	}
	if _, err := os.Stat(displaced); err != nil {
		t.Fatalf("displaced worktree: %v", err)
	}
	branchRaw, err := exec.Command("git", "-C", repo, "rev-parse", "refs/heads/wt-target").Output()
	if err != nil || strings.TrimSpace(string(branchRaw)) != head {
		t.Fatalf("branch = %q, want %s: %v", branchRaw, head, err)
	}
	displacedRaw, err := exec.Command("git", "-C", repo, "rev-parse", "refs/amq-zap/displaced/"+tx+"/wt-target").Output()
	if err != nil || strings.TrimSpace(string(displacedRaw)) != oldHead {
		t.Fatalf("displaced ref = %q, want %s: %v", displacedRaw, oldHead, err)
	}
	if err := InstallWorktrees(context.Background(), []zaptx.PlanWorktree{plan}); err != nil {
		t.Fatalf("terminal replay: %v", err)
	}
}
