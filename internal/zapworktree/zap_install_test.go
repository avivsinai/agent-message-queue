package zapworktree

import (
	"context"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/workspace"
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
		PriorHead: oldHead, PriorBranch: priorBranch(t, target),
		PriorContentDigest: targetContent, PriorIndexDigest: targetEntry.IndexTree,
		FinalContentDigest: prepared.content, FinalIndexDigest: prepared.entry.IndexTree,
	}
	if err := InstallWorktrees(zapTestContext(t), []zaptx.PlanWorktree{plan}); err != nil {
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
	if err := InstallWorktrees(zapTestContext(t), []zaptx.PlanWorktree{plan}); err != nil {
		t.Fatalf("terminal replay: %v", err)
	}
}

type zapPreparedInstallStage struct {
	entry   ZapWorktreeEntry
	content string
}

func zapPrepareInstallStage(t *testing.T, repo, stage, tx string, raw []byte) zapPreparedInstallStage {
	t.Helper()
	ctx := zapTestContext(t)
	source := zapInitRepo(t)
	zapWrite(t, filepath.Join(source, "prepared.txt"), string(raw), 0o644)
	zapGit(t, source, "add", "prepared.txt")
	zapGit(t, source, "commit", "-q", "-m", "prepared")
	entry := ZapWorktreeEntry{ID: "incoming", Path: "incoming", HeadOID: zapHeadOID(t, source), IndexTree: zapIndexTree(t, source), Files: []ZapWorktreeFile{{Path: "prepared.txt", Mode: "100644", Size: int64(len(raw)), SHA256: zapSHA256Hex(raw)}}}
	if _, err := runZapGit(ctx, repo, "fetch", source, "HEAD:refs/amq-zap/"+tx+"/incoming/head"); err != nil {
		t.Fatalf("fetch staged objects: %v", err)
	}
	if err := zapBuildStagedWorktree(ctx, repo, stage, tx, entry, map[string][]byte{"incoming/prepared.txt": raw}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := zapSnapshotWorktree(ctx, repo, stage, tx)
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
	plan := zaptx.PlanWorktree{Target: target, Stage: stage, Head: prepared.entry.HeadOID, PriorHead: "absent", BranchOld: "absent",
		FinalCommonDir: filepath.Join(repo, ".git"), FinalAdminDir: zapWorktreeGitDir(stage),
		PriorContentDigest: "absent", PriorIndexDigest: "absent", FinalContentDigest: prepared.content, FinalIndexDigest: prepared.entry.IndexTree}
	if err := InstallWorktrees(zapTestContext(t), []zaptx.PlanWorktree{plan}); err != nil {
		t.Fatal(err)
	}
	if got := zapRead(t, filepath.Join(target, "prepared.txt")); got != "fresh\n" {
		t.Fatalf("fresh import = %q", got)
	}
	if err := InstallWorktrees(zapTestContext(t), []zaptx.PlanWorktree{plan}); err != nil {
		t.Fatalf("terminal fresh replay: %v", err)
	}
	if out, err := exec.Command("git", "-C", repo, "worktree", "move", target, stage).CombinedOutput(); err != nil {
		t.Fatalf("restore staged fresh fixture: %v: %s", err, out)
	}
	if out, err := exec.Command("git", "-C", repo, "worktree", "remove", "--force", stage).CombinedOutput(); err != nil {
		t.Fatalf("remove lost stage fixture: %v: %s", err, out)
	}
	if err := InstallWorktrees(zapTestContext(t), []zaptx.PlanWorktree{plan}); err == nil {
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
		PriorHead: entry.HeadOID, PriorBranch: entry.Branch,
		PriorContentDigest: content, PriorIndexDigest: entry.IndexTree, FinalContentDigest: content, FinalIndexDigest: entry.IndexTree}
	if err := InstallWorktrees(zapTestContext(t), []zaptx.PlanWorktree{plan}); err != nil {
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
		PriorHead: prior.HeadOID, PriorBranch: "wt-interrupted",
		PriorContentDigest: priorContent, PriorIndexDigest: prior.IndexTree, FinalContentDigest: prepared.content, FinalIndexDigest: prepared.entry.IndexTree}
	if out, err := exec.Command("git", "-C", repo, "worktree", "move", target, displaced).CombinedOutput(); err != nil {
		t.Fatalf("interrupted displacement: %v: %s", err, out)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("manual displacement left target: %v", err)
	}
	if err := InstallWorktrees(zapTestContext(t), []zaptx.PlanWorktree{plan}); err != nil {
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
	// A crash after detachment but before locking resumes the lock only.
	zapGit(t, repo, "worktree", "unlock", displaced)
	if err := InstallWorktrees(zapTestContext(t), []zaptx.PlanWorktree{plan}); err != nil {
		t.Fatalf("resume detached before lock: %v", err)
	}
	if got := zapRead(t, filepath.Join(zapWorktreeGitDir(displaced), "locked")); got != "amq-zap-displaced:"+tx+"\n" {
		t.Fatalf("resumed lock = %q", got)
	}
}

func priorBranch(t *testing.T, path string) string {
	t.Helper()
	out, err := runZapGit(context.Background(), path, "symbolic-ref", "--quiet", "HEAD")
	if workspace.GitExitOne(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(strings.TrimSpace(out.String()), "refs/heads/")
}

func TestZapInstallWorktreesRejectsMainTarget(t *testing.T) {
	repo := zapInitRepo(t)
	tx := strings.Repeat("5", 32)
	stage := filepath.Join(filepath.Dir(repo), "amq-zap-stage-"+tx, "incoming")
	prepared := zapPrepareInstallStage(t, repo, stage, tx, []byte("no-main\n"))
	plan := zaptx.PlanWorktree{Target: repo, Stage: stage, Head: prepared.entry.HeadOID,
		FinalCommonDir: filepath.Join(repo, ".git"), FinalAdminDir: zapWorktreeGitDir(stage), PriorContentDigest: "absent", PriorIndexDigest: "absent", FinalContentDigest: prepared.content, FinalIndexDigest: prepared.entry.IndexTree}
	if err := InstallWorktrees(zapTestContext(t), []zaptx.PlanWorktree{plan}); err == nil {
		t.Fatal("main worktree target was accepted")
	}
	if _, err := os.Stat(stage); err != nil {
		t.Fatalf("main-target refusal changed stage: %v", err)
	}
}

// zapClonePreparedReturnPlan makes an independent, real Git copy of a
// prepared scenario. Git repairs the copied links without changing refs,
// objects, indexes or branches, so each table row keeps the same starting
// state without repeating the export, import and stage preparation.
func zapClonePreparedReturnPlan(t *testing.T, plan zaptx.PlanWorktree, repo string, sourceWorktrees ...string) (zaptx.PlanWorktree, string) {
	return zapCopyPreparedScenario(t, plan, repo, true, sourceWorktrees...)
}

func zapCopyPreparedScenario(t *testing.T, plan zaptx.PlanWorktree, repo string, keepSources bool, sourceWorktrees ...string) (zaptx.PlanWorktree, string) {
	t.Helper()
	root := t.TempDir()
	copyRepo := filepath.Join(root, "repo")
	copyTarget := filepath.Join(root, "target")
	copyStage := ""
	if plan.Stage != "" {
		copyStage = filepath.Join(root, "amq-zap-stage-"+planWorktreeTx(plan.Stage), filepath.Base(plan.Stage))
	}
	copies := map[string]string{repo: copyRepo}
	if plan.Target != "" {
		copies[plan.Target] = copyTarget
	}
	if plan.Stage != "" {
		copies[plan.Stage] = copyStage
	}
	copySources := make([]string, 0, len(sourceWorktrees))
	for i, source := range sourceWorktrees {
		copySource := filepath.Join(root, "source-"+strconv.Itoa(i))
		if source == plan.Target {
			copySource = copyTarget
		}
		if source == plan.Stage {
			copySource = copyStage
		}
		copies[source] = copySource
		copySources = append(copySources, copySource)
	}
	for src, dest := range copies {
		zapCopyFixtureTree(t, src, dest)
	}
	ctx := zapTestContext(t)
	registered := []string{}
	if plan.Target != "" {
		registered = append(registered, copyTarget)
	}
	if plan.Stage != "" {
		registered = append(registered, copyStage)
	}
	registered = append(registered, copySources...)
	if _, err := runZapGit(ctx, copyRepo, append([]string{"worktree", "repair"}, registered...)...); err != nil {
		t.Fatalf("repair copied registrations: %v", err)
	}
	for _, worktree := range registered {
		if _, err := runZapGit(ctx, worktree, "worktree", "repair"); err != nil {
			t.Fatalf("repair copied Git file: %v", err)
		}
	}
	if !keepSources {
		for _, source := range copySources {
			if _, err := runZapGit(ctx, copyRepo, "worktree", "remove", "--force", source); err != nil {
				t.Fatalf("remove copied source worktree: %v", err)
			}
		}
	}
	if plan.Target != "" {
		plan.Target = copyTarget
	}
	if plan.Stage != "" {
		plan.Stage = copyStage
	}
	if plan.Displaced != "" {
		plan.Displaced = filepath.Join(root, "amq-zap-displaced-"+planWorktreeTx(plan.Stage), filepath.Base(plan.Displaced))
		if err := os.MkdirAll(filepath.Dir(plan.Displaced), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if plan.CommonDir != "" {
		plan.CommonDir = filepath.Join(copyRepo, ".git")
		plan.FinalCommonDir = plan.CommonDir
	}
	if plan.Target != "" {
		plan.AdminDir = zapWorktreeGitDir(copyTarget)
	}
	if plan.Stage != "" {
		plan.FinalAdminDir = zapWorktreeGitDir(copyStage)
	}
	return plan, copyRepo
}

func zapCopiedExportSource(t *testing.T, repo string, worktrees ...string) (string, string) {
	t.Helper()
	root := t.TempDir()
	copyRepo := filepath.Join(root, "repo")
	copySource := filepath.Join(root, "source")
	zapCopyFixtureTree(t, repo, copyRepo)
	for _, source := range worktrees {
		zapCopyFixtureTree(t, source, copySource)
	}
	ctx := zapTestContext(t)
	if _, err := runZapGit(ctx, copyRepo, "worktree", "repair", copySource); err != nil {
		t.Fatal(err)
	}
	if _, err := runZapGit(ctx, copySource, "worktree", "repair"); err != nil {
		t.Fatal(err)
	}
	return copyRepo, copySource
}

func zapCopyFixtureTree(t *testing.T, source, destination string) {
	t.Helper()
	if err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		dest := filepath.Join(destination, relative)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return os.MkdirAll(dest, info.Mode().Perm())
		case entry.Type()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(target, dest)
		case !entry.Type().IsRegular():
			t.Fatalf("unsupported fixture file type: %s", path)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
		if err != nil {
			_ = in.Close()
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			_ = in.Close()
			return err
		}
		if err := in.Close(); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	}); err != nil {
		t.Fatalf("copy prepared Git fixture: %v", err)
	}
}

func zapPreparedReturnPlan(t *testing.T, branch string) (zaptx.PlanWorktree, string) {
	t.Helper()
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
	oldRaw, err := exec.Command("git", "-C", target, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	oldHead := strings.TrimSpace(string(oldRaw))
	return zaptx.PlanWorktree{Target: target, Stage: stage, Displaced: displaced,
		CommonDir: filepath.Join(repo, ".git"), FinalCommonDir: filepath.Join(repo, ".git"), AdminDir: zapWorktreeGitDir(target), FinalAdminDir: zapWorktreeGitDir(stage),
		Branch: branch, BranchOld: oldHead, Head: prepared.entry.HeadOID, PriorHead: oldHead, PriorBranch: priorBranch(t, target),
		PriorContentDigest: targetContent, PriorIndexDigest: targetEntry.IndexTree, FinalContentDigest: prepared.content, FinalIndexDigest: prepared.entry.IndexTree}, repo
}

func TestZapInstallWorktreesRejectsHeadAndLockDrift(t *testing.T) {
	preparedPlan, preparedRepo := zapPreparedReturnPlan(t, "wt-target")
	for _, test := range []struct {
		name  string
		drift func(*testing.T, zaptx.PlanWorktree, string)
		check func(*testing.T, zaptx.PlanWorktree)
	}{
		{name: "same tree staged HEAD", drift: func(t *testing.T, w zaptx.PlanWorktree, _ string) {
			zapGit(t, w.Stage, "commit", "--allow-empty", "-m", "same tree drift")
		}, check: func(t *testing.T, w zaptx.PlanWorktree) {
			if _, err := os.Stat(w.Target); err != nil {
				t.Fatalf("target changed: %v", err)
			}
			if _, err := os.Stat(w.Displaced); !os.IsNotExist(err) {
				t.Fatalf("displaced after refusal: %v", err)
			}
		}},
		{name: "same commit prior branch", drift: func(t *testing.T, w zaptx.PlanWorktree, _ string) {
			zapGit(t, w.Target, "checkout", "-b", "foreign-branch")
		}, check: func(t *testing.T, w zaptx.PlanWorktree) {
			if _, err := os.Stat(w.Displaced); !os.IsNotExist(err) {
				t.Fatalf("displaced after refusal: %v", err)
			}
		}},
		{name: "same commit detached prior", drift: func(t *testing.T, w zaptx.PlanWorktree, _ string) {
			// Focused review: detached HEAD must not satisfy a recorded branch.
			zapGit(t, w.Target, "checkout", "--detach", w.PriorHead)
		}, check: func(t *testing.T, w zaptx.PlanWorktree) {
			if _, err := os.Stat(w.Stage); err != nil {
				t.Fatalf("stage changed: %v", err)
			}
			if _, err := os.Stat(w.Displaced); !os.IsNotExist(err) {
				t.Fatalf("displaced after refusal: %v", err)
			}
		}},
		{name: "foreign displaced lock", drift: func(t *testing.T, w zaptx.PlanWorktree, repo string) {
			zapGit(t, repo, "worktree", "move", w.Target, w.Displaced)
			zapGit(t, repo, "worktree", "lock", "--reason", "foreign-owner", w.Displaced)
		}, check: func(t *testing.T, w zaptx.PlanWorktree) {
			locked, err := os.ReadFile(filepath.Join(zapWorktreeGitDir(w.Displaced), "locked"))
			if err != nil || strings.TrimSpace(string(locked)) != "foreign-owner" {
				t.Fatalf("foreign lock changed: %q %v", locked, err)
			}
			head, err := runZapGit(context.Background(), w.Displaced, "symbolic-ref", "--quiet", "HEAD")
			if err != nil || strings.TrimSpace(head.String()) != "refs/heads/"+w.PriorBranch {
				t.Fatalf("HEAD changed before refusal: %q %v", head.String(), err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, repo := zapClonePreparedReturnPlan(t, preparedPlan, preparedRepo)
			test.drift(t, plan, repo)
			if err := InstallWorktrees(zapTestContext(t), []zaptx.PlanWorktree{plan}); err == nil {
				t.Fatal("drift accepted")
			}
			test.check(t, plan)
		})
	}
}

func TestZapInstallWorktreesDetachedReturnRoundTrip(t *testing.T) {
	plan, _ := zapPreparedReturnPlan(t, "")
	zapGit(t, plan.Target, "checkout", "--detach", plan.PriorHead)
	plan.PriorBranch, plan.BranchOld = "", "absent"
	wrapped := zaptx.Plan{Version: zaptx.PlanVersion, Tx: planWorktreeTx(plan.Stage), Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32), Epoch: 1, Entries: []zaptx.PlanEntry{}, Worktrees: []zaptx.PlanWorktree{plan}}
	encoded, err := zaptx.MarshalPlan(wrapped)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := zaptx.DecodePlan(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if err := InstallWorktrees(context.Background(), decoded.Worktrees); err != nil {
		t.Fatal(err)
	}
	if err := InstallWorktrees(context.Background(), decoded.Worktrees); err != nil {
		t.Fatalf("detached replay: %v", err)
	}
	for _, path := range []string{plan.Target, plan.Displaced} {
		out, err := runZapGit(context.Background(), path, "symbolic-ref", "--quiet", "HEAD")
		if !workspace.GitExitOne(err) {
			t.Fatalf("%s is not detached: %q %v", path, out.String(), err)
		}
	}
}

func TestZapInstallWorktreesResumesBranchTransition(t *testing.T) {
	// Review #2464: placement, incoming ref CAS, and symbolic attachment are
	// separate durable steps. Replay accepts each exact intermediate identity.
	preparedPlan, preparedRepo := zapPreparedReturnPlan(t, "wt-target")
	for _, test := range []struct {
		name    string
		branch  string
		prepare func(*testing.T, zaptx.PlanWorktree, string)
	}{
		{name: "placement before CAS", branch: "wt-target", prepare: func(t *testing.T, w zaptx.PlanWorktree, repo string) {
			zapParkAndPlace(t, w, repo)
		}},
		{name: "CAS before symbolic HEAD", branch: "wt-target", prepare: func(t *testing.T, w zaptx.PlanWorktree, repo string) {
			zapParkAndPlace(t, w, repo)
			zapCASIncomingBranch(t, w, repo)
		}},
		{name: "attached prior detached incoming", branch: ""},
		{name: "new incoming branch", branch: "zap-new-branch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w, repo := zapClonePreparedReturnPlan(t, preparedPlan, preparedRepo)
			w.Branch = test.branch
			if test.branch == "" || test.branch == "zap-new-branch" {
				w.BranchOld = "absent"
			}
			if test.prepare != nil {
				test.prepare(t, w, repo)
			}
			if err := InstallWorktrees(zapTestContext(t), []zaptx.PlanWorktree{w}); err != nil {
				t.Fatal(err)
			}
			if got := priorBranch(t, w.Target); got != test.branch {
				t.Fatalf("incoming symbolic branch = %q, want %q", got, test.branch)
			}
			parked, err := VerifyZapWorktreeIdentity(t.Context(), ZapWorktreeIdentity{Path: w.Displaced, Head: w.PriorHead, Branch: "", ContentDigest: w.PriorContentDigest, IndexTree: w.PriorIndexDigest})
			if err != nil {
				t.Fatal(err)
			}
			if got := zapRead(t, filepath.Join(parked.AdminDir, "locked")); got != "amq-zap-displaced:"+planWorktreeTx(w.Stage)+"\n" {
				t.Fatalf("displaced lock = %q", got)
			}
		})
	}
}

func zapParkAndPlace(t *testing.T, w zaptx.PlanWorktree, repo string) {
	t.Helper()
	zapGit(t, repo, "worktree", "move", w.Target, w.Displaced)
	if err := secureDisplacedWorktree(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	zapGit(t, repo, "worktree", "move", w.Stage, w.Target)
}

func zapCASIncomingBranch(t *testing.T, w zaptx.PlanWorktree, repo string) {
	t.Helper()
	displacedRef := "refs/amq-zap/displaced/" + planWorktreeTx(w.Stage) + "/" + w.Branch
	if err := zapUpdateRefs(context.Background(), repo, zapRefCommands([][2]string{{displacedRef, w.BranchOld}, {zapBranchRef(w.Branch), w.Head}}, nil)); err != nil {
		t.Fatal(err)
	}
}
