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
	prepared := zapPrepareInstallStage(t, repo, stage, tx, []byte("prepared\n"))
	displaced := filepath.Join(filepath.Dir(repo), "amq-zap-displaced-"+tx, "parked")
	if err := os.MkdirAll(filepath.Dir(displaced), 0o755); err != nil {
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
	oldRaw, err := exec.Command("git", "-C", target, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	oldHead := strings.TrimSpace(string(oldRaw))
	plan := zaptx.PlanWorktree{
		Target: target, Stage: stage, Displaced: displaced,
		CommonDir: filepath.Join(repo, ".git"), FinalCommonDir: filepath.Join(repo, ".git"), AdminDir: admin, FinalAdminDir: zapWorktreeGitDir(stage),
		Branch: "wt-target", BranchOld: oldHead, Head: prepared.entry.HeadOID,
		PriorContentDigest: targetContent, PriorIndexDigest: targetEntry.IndexTree,
		FinalContentDigest: prepared.content, FinalIndexDigest: prepared.entry.IndexTree,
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
	if err != nil || strings.TrimSpace(string(branchRaw)) != prepared.entry.HeadOID {
		t.Fatalf("branch = %q, want %s: %v", branchRaw, prepared.entry.HeadOID, err)
	}
	displacedRaw, err := exec.Command("git", "-C", repo, "rev-parse", "refs/amq-zap/displaced/"+tx+"/wt-target").Output()
	if err != nil || strings.TrimSpace(string(displacedRaw)) != oldHead {
		t.Fatalf("displaced ref = %q, want %s: %v", displacedRaw, oldHead, err)
	}
	if err := InstallWorktrees(context.Background(), []zaptx.PlanWorktree{plan}); err != nil {
		t.Fatalf("terminal replay: %v", err)
	}
}

type zapPreparedInstallStage struct {
	entry   ZapWorktreeEntry
	content string
}

func zapPrepareInstallStage(t *testing.T, repo, stage, tx string, raw []byte) zapPreparedInstallStage {
	t.Helper()
	source := filepath.Join(t.TempDir(), "source")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init"}, {"config", "user.email", "zap@example.invalid"}, {"config", "user.name", "Zap Test"}} {
		if out, err := exec.Command("git", append([]string{"-C", source}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("source %v: %v: %s", args, err, out)
		}
	}
	zapWrite(t, filepath.Join(source, "prepared.txt"), string(raw), 0o644)
	for _, args := range [][]string{{"add", "prepared.txt"}, {"commit", "-m", "prepared"}} {
		if out, err := exec.Command("git", append([]string{"-C", source}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("source %v: %v: %s", args, err, out)
		}
	}
	headRaw, err := exec.Command("git", "-C", source, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	treeRaw, err := exec.Command("git", "-C", source, "rev-parse", "HEAD^{tree}").Output()
	if err != nil {
		t.Fatal(err)
	}
	entry := ZapWorktreeEntry{ID: "incoming", Path: "incoming", HeadOID: strings.TrimSpace(string(headRaw)), IndexTree: strings.TrimSpace(string(treeRaw)), Files: []ZapWorktreeFile{{Path: "prepared.txt", Mode: "100644", Size: int64(len(raw)), SHA256: zapSHA256Hex(raw)}}}
	if out, err := exec.Command("git", "-C", repo, "fetch", source, "HEAD:refs/amq-zap/"+tx+"/incoming/head").CombinedOutput(); err != nil {
		t.Fatalf("fetch staged objects: %v: %s", err, out)
	}
	if err := zapBuildStagedWorktree(context.Background(), repo, stage, tx, entry, map[string][]byte{"incoming/prepared.txt": raw}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := zapSnapshotWorktree(context.Background(), repo, stage, tx)
	if err != nil {
		t.Fatal(err)
	}
	content, err := DigestWorktreeFiles(*snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return zapPreparedInstallStage{entry: entry, content: content}
}

func TestZapInstallWorktreesFreshImportAndLostStage(t *testing.T) {
	// Review #2464: an absent prior target must be an insertion, never a
	// displacement; stage and target both absent is lost data, not completion.
	repo := zapInitRepo(t)
	tx := strings.Repeat("2", 32)
	stage := filepath.Join(filepath.Dir(repo), "amq-zap-stage-"+tx, "incoming")
	prepared := zapPrepareInstallStage(t, repo, stage, tx, []byte("fresh\n"))
	target := filepath.Join(t.TempDir(), "fresh-target")
	plan := zaptx.PlanWorktree{Target: target, Stage: stage, Head: prepared.entry.HeadOID, BranchOld: "absent",
		FinalCommonDir: filepath.Join(repo, ".git"), FinalAdminDir: zapWorktreeGitDir(stage),
		PriorContentDigest: "absent", PriorIndexDigest: "absent", FinalContentDigest: prepared.content, FinalIndexDigest: prepared.entry.IndexTree}
	if err := InstallWorktrees(context.Background(), []zaptx.PlanWorktree{plan}); err != nil {
		t.Fatal(err)
	}
	if got := zapRead(t, filepath.Join(target, "prepared.txt")); got != "fresh\n" {
		t.Fatalf("fresh import = %q", got)
	}
	if err := InstallWorktrees(context.Background(), []zaptx.PlanWorktree{plan}); err != nil {
		t.Fatalf("terminal fresh replay: %v", err)
	}
	if out, err := exec.Command("git", "-C", repo, "worktree", "move", target, stage).CombinedOutput(); err != nil {
		t.Fatalf("restore staged fresh fixture: %v: %s", err, out)
	}
	if out, err := exec.Command("git", "-C", repo, "worktree", "remove", "--force", stage).CombinedOutput(); err != nil {
		t.Fatalf("remove lost stage fixture: %v: %s", err, out)
	}
	if err := InstallWorktrees(context.Background(), []zaptx.PlanWorktree{plan}); err == nil {
		t.Fatal("missing stage and target was accepted")
	}
}

func TestZapInstallWorktreesUnchangedContentUsesAdminTuple(t *testing.T) {
	// Review #2464: equal content must not classify an unchanged return as
	// already final; the administrative side decides which tuple is present.
	repo := zapInitRepo(t)
	target := zapAddWorktree(t, repo, "same")
	tx := strings.Repeat("3", 32)
	stage := filepath.Join(filepath.Dir(repo), "amq-zap-stage-"+tx, "incoming")
	entry, err := zapSnapshotWorktree(context.Background(), repo, target, tx)
	if err != nil {
		t.Fatal(err)
	}
	content, err := DigestWorktreeFiles(*entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := zapUpdateRefs(context.Background(), repo, zapRefCommands([][2]string{{zapRefHead(tx, "incoming"), entry.HeadOID}}, nil)); err != nil {
		t.Fatal(err)
	}
	stageEntry := *entry
	stageEntry.ID = "incoming"
	stageEntry.Path = "incoming"
	sidecars := map[string][]byte{}
	for _, file := range stageEntry.Files {
		raw, readErr := os.ReadFile(filepath.Join(target, file.Path))
		if readErr != nil {
			t.Fatal(readErr)
		}
		sidecars[stageEntry.ID+"/"+file.Path] = raw
	}
	if err := zapBuildStagedWorktree(context.Background(), repo, stage, tx, stageEntry, sidecars); err != nil {
		t.Fatal(err)
	}
	displaced := filepath.Join(filepath.Dir(repo), "amq-zap-displaced-"+tx, "parked")
	if err := os.MkdirAll(filepath.Dir(displaced), 0o755); err != nil {
		t.Fatal(err)
	}
	plan := zaptx.PlanWorktree{Target: target, Stage: stage, Displaced: displaced,
		CommonDir: filepath.Join(repo, ".git"), AdminDir: zapWorktreeGitDir(target), FinalCommonDir: filepath.Join(repo, ".git"), FinalAdminDir: zapWorktreeGitDir(stage),
		Branch: entry.Branch, BranchOld: entry.HeadOID, Head: entry.HeadOID,
		PriorContentDigest: content, PriorIndexDigest: entry.IndexTree, FinalContentDigest: content, FinalIndexDigest: entry.IndexTree}
	if err := InstallWorktrees(context.Background(), []zaptx.PlanWorktree{plan}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatalf("unchanged stage still exists: %v", err)
	}
	if _, err := os.Stat(displaced); err != nil {
		t.Fatalf("unchanged prior was not displaced: %v", err)
	}
}

func TestZapInstallWorktreesResumesMoveBeforeLock(t *testing.T) {
	// Review #2464: interruption after target->displaced but before lock must
	// detach the old HEAD, take the tx lock, sync both parents, then continue.
	repo := zapInitRepo(t)
	target := zapAddWorktree(t, repo, "interrupted")
	tx := strings.Repeat("4", 32)
	stage := filepath.Join(filepath.Dir(repo), "amq-zap-stage-"+tx, "incoming")
	prepared := zapPrepareInstallStage(t, repo, stage, tx, []byte("resumed\n"))
	prior, err := zapSnapshotWorktree(context.Background(), repo, target, tx)
	if err != nil {
		t.Fatal(err)
	}
	priorContent, err := DigestWorktreeFiles(*prior)
	if err != nil {
		t.Fatal(err)
	}
	displaced := filepath.Join(filepath.Dir(repo), "amq-zap-displaced-"+tx, "parked")
	if err := os.MkdirAll(filepath.Dir(displaced), 0o755); err != nil {
		t.Fatal(err)
	}
	plan := zaptx.PlanWorktree{Target: target, Stage: stage, Displaced: displaced,
		CommonDir: filepath.Join(repo, ".git"), AdminDir: zapWorktreeGitDir(target), FinalCommonDir: filepath.Join(repo, ".git"), FinalAdminDir: zapWorktreeGitDir(stage),
		Branch: "wt-interrupted", BranchOld: prior.HeadOID, Head: prepared.entry.HeadOID,
		PriorContentDigest: priorContent, PriorIndexDigest: prior.IndexTree, FinalContentDigest: prepared.content, FinalIndexDigest: prepared.entry.IndexTree}
	if out, err := exec.Command("git", "-C", repo, "worktree", "move", target, displaced).CombinedOutput(); err != nil {
		t.Fatalf("interrupted displacement: %v: %s", err, out)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("manual displacement left target: %v", err)
	}
	if err := InstallWorktrees(context.Background(), []zaptx.PlanWorktree{plan}); err != nil {
		t.Fatalf("resume install: %v", err)
	}
	if got := zapRead(t, filepath.Join(target, "prepared.txt")); got != "resumed\n" {
		t.Fatalf("resumed content = %q", got)
	}
	if raw, err := exec.Command("git", "-C", displaced, "symbolic-ref", "-q", "HEAD").CombinedOutput(); err == nil {
		t.Fatalf("displaced HEAD still attached: %s", raw)
	}
	if got := zapRead(t, filepath.Join(zapWorktreeGitDir(displaced), "locked")); got != "amq-zap-displaced:"+tx+"\n" {
		t.Fatalf("displaced lock = %q", got)
	}
}

func TestZapInstallWorktreesRejectsMainTarget(t *testing.T) {
	repo := zapInitRepo(t)
	tx := strings.Repeat("5", 32)
	stage := filepath.Join(filepath.Dir(repo), "amq-zap-stage-"+tx, "incoming")
	prepared := zapPrepareInstallStage(t, repo, stage, tx, []byte("no-main\n"))
	plan := zaptx.PlanWorktree{Target: repo, Stage: stage, Head: prepared.entry.HeadOID,
		FinalCommonDir: filepath.Join(repo, ".git"), FinalAdminDir: zapWorktreeGitDir(stage), PriorContentDigest: "absent", PriorIndexDigest: "absent", FinalContentDigest: prepared.content, FinalIndexDigest: prepared.entry.IndexTree}
	if err := InstallWorktrees(context.Background(), []zaptx.PlanWorktree{plan}); err == nil {
		t.Fatal("main worktree target was accepted")
	}
	if _, err := os.Stat(stage); err != nil {
		t.Fatalf("main-target refusal changed stage: %v", err)
	}
}
