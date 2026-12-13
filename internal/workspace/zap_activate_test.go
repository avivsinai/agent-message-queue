//go:build darwin || linux

package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

func TestActivateTwoRootsReplacementAndRealWorktree(t *testing.T) {
	tx := strings.Repeat("2", 32)
	rootA := t.TempDir()
	rootB := t.TempDir()
	for _, root := range []string{rootA, rootB} {
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
	}
	kept := filepath.Join(rootA, "agents", "a", "inbox", "new")
	if err := os.MkdirAll(kept, 0700); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(kept, "message"), "keep\n", 0600)
	planA := zaptx.Plan{Version: zaptx.PlanVersion, Tx: tx, Digest: strings.Repeat("a", 64), Nonce: strings.Repeat("a", 32), Epoch: 1,
		Entries: []zaptx.PlanEntry{{Op: "keep", Target: "agents/a/inbox/new", Prior: activationDigest(t, rootA, "agents/a/inbox/new")}}, Worktrees: []zaptx.PlanWorktree{}}
	planA.Entries[0].Final = planA.Entries[0].Prior
	activationGrant(t, rootA, filepath.Join(t.TempDir(), "control"), "integrated-a", planA)

	replaced := filepath.Join(rootB, "agents", "b", "inbox", "cur")
	if err := os.MkdirAll(replaced, 0700); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(replaced, "message"), "old\n", 0600)
	entry := zaptx.PlanEntry{Op: "place", Target: "agents/b/inbox/cur", Stage: filepath.Join("meta", "zap", tx, "stage", "agents/b/inbox/cur"), Displaced: filepath.Join("meta", "zap", tx, "displaced", "agents/b/inbox/cur"), Prior: activationDigest(t, rootB, "agents/b/inbox/cur")}
	if err := os.MkdirAll(filepath.Join(rootB, entry.Stage), 0700); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(rootB, entry.Stage, "message"), "new\n", 0600)
	entry.Final = activationDigest(t, rootB, entry.Stage)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(rootB, entry.Displaced)), 0700); err != nil {
		t.Fatal(err)
	}

	// CI macOS exposes TempDir through /var while Git resolves /private/var.
	// Exercise that canonicalization with a real symlink on every platform.
	tmp := t.TempDir()
	base := filepath.Join(tmp, "alias")
	if err := os.Symlink(tmp, base); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main", "."}, {"config", "user.email", "t@example.com"}, {"config", "user.name", "t"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	zapWrite(t, filepath.Join(repo, "tracked.txt"), "one\n", 0600)
	for _, args := range [][]string{{"add", "tracked.txt"}, {"commit", "-q", "-m", "init"}} {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	target := filepath.Join(filepath.Dir(repo), "wt")
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-b", "integrated", target, "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("target worktree: %v: %s", err, out)
	}
	stage := filepath.Join(filepath.Dir(repo), "amq-zap-stage-"+tx, "entry")
	if err := os.MkdirAll(filepath.Dir(stage), 0700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "--detach", stage, "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("stage worktree: %v: %s", err, out)
	}
	zapWrite(t, filepath.Join(stage, "prepared.txt"), "prepared\n", 0600)
	for _, args := range [][]string{{"add", "prepared.txt"}, {"commit", "-m", "prepared"}} {
		if out, err := exec.Command("git", append([]string{"-C", stage}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("stage %v: %v: %s", args, err, out)
		}
	}
	targetEntry, err := zapSnapshotWorktree(context.Background(), repo, target, tx)
	if err != nil {
		t.Fatal(err)
	}
	stageEntry, err := zapSnapshotWorktree(context.Background(), repo, stage, tx)
	if err != nil {
		t.Fatal(err)
	}
	targetContent, err := DigestWorktreeFiles(*targetEntry)
	if err != nil {
		t.Fatal(err)
	}
	stageContent, err := DigestWorktreeFiles(*stageEntry)
	if err != nil {
		t.Fatal(err)
	}
	headRaw, err := exec.Command("git", "-C", stage, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	oldRaw, err := exec.Command("git", "-C", target, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	common, err := exec.Command("git", "-C", target, "rev-parse", "--git-common-dir").Output()
	if err != nil {
		t.Fatal(err)
	}
	finalCommon, err := exec.Command("git", "-C", stage, "rev-parse", "--git-common-dir").Output()
	if err != nil {
		t.Fatal(err)
	}
	displaced := filepath.Join(filepath.Dir(repo), "amq-zap-displaced-"+tx, "entry")
	if err := os.MkdirAll(filepath.Dir(displaced), 0700); err != nil {
		t.Fatal(err)
	}
	worktree := zaptx.PlanWorktree{Target: target, Stage: stage, Displaced: displaced,
		AdminDir: zapWorktreeGitDir(target), CommonDir: strings.TrimSpace(string(common)),
		FinalAdminDir: zapWorktreeGitDir(stage), FinalCommonDir: strings.TrimSpace(string(finalCommon)),
		Branch: "integrated", BranchOld: strings.TrimSpace(string(oldRaw)), Head: strings.TrimSpace(string(headRaw)),
		PriorContentDigest: targetContent, PriorIndexDigest: targetEntry.IndexTree,
		FinalContentDigest: stageContent, FinalIndexDigest: stageEntry.IndexTree}
	planB := zaptx.Plan{Version: zaptx.PlanVersion, Tx: tx, Digest: strings.Repeat("b", 64), Nonce: strings.Repeat("b", 32), Epoch: 1,
		Entries: []zaptx.PlanEntry{entry}, Worktrees: []zaptx.PlanWorktree{worktree}}
	activationGrant(t, rootB, filepath.Join(t.TempDir(), "control"), "integrated-b", planB)

	if err := zaptx.Activate(context.Background(), rootA, tx, zaptx.ActivationOptions{InstallWorktrees: InstallWorktrees}); err != nil {
		t.Fatal(err)
	}
	crash := errors.New("crash after real worktree move")
	options := zaptx.ActivationOptions{InstallWorktrees: InstallWorktrees, AfterOp: func(kind string, _ int) error {
		if kind == "worktree" {
			return crash
		}
		return nil
	}}
	if err := zaptx.Activate(context.Background(), rootB, tx, options); !errors.Is(err, crash) {
		t.Fatalf("worktree crash: %v", err)
	}
	options.AfterOp = nil
	if err := zaptx.Activate(context.Background(), rootB, tx, options); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(replaced, "message")); err != nil || string(data) != "new\n" {
		t.Fatalf("replacement = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(displaced, "tracked.txt")); err != nil || string(data) != "one\n" {
		t.Fatalf("displaced worktree = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "prepared.txt")); err != nil || string(data) != "prepared\n" {
		t.Fatalf("installed worktree = %q, %v", data, err)
	}
	for _, root := range []string{rootA, rootB} {
		view, err := zaptx.Read(root, tx)
		if err != nil || view.Phase != "active" {
			t.Fatalf("root %s phase = %+v, %v", root, view, err)
		}
	}
}

func activationGrant(t *testing.T, root, control, env string, plan zaptx.Plan) {
	t.Helper()
	begin := zaptx.Begin{Env: env, Role: zaptx.Destination, SrcSlot: "a", DstSlot: "b", Peer: "peer", Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
	if err := zapgate.SlotAdd(root, control, env, begin.DstSlot); err != nil {
		t.Fatal(err)
	}
	hello := zaptx.Hello{Proto: 1, Tx: plan.Tx, Env: begin.Env, Role: zaptx.Source, SrcSlot: begin.SrcSlot, DstSlot: begin.DstSlot, Epoch: begin.Epoch, Predecessor: begin.Predecessor, Nonce: begin.Nonce}
	if err := zaptx.Start(root, begin.Peer, hello, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		return zaptx.Slot{Env: begin.Env, Local: begin.DstSlot, Remote: begin.SrcSlot, Peer: begin.Peer, Role: zaptx.Destination}, zaptx.History{GrantHash: begin.Predecessor}, nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := zaptx.MarshalPlan(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(control, "plans"), 0700); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(control, "plans", plan.Tx+".json"), string(raw), 0600)
	sum := sha256.Sum256(raw)
	prepared := zaptx.Prepared{Tx: plan.Tx, Digest: plan.Digest, Nonce: plan.Nonce}
	if err := zaptx.Append(root, plan.Tx, zaptx.Record{Phase: "prepared", Digest: plan.Digest, Nonce: plan.Nonce, Plan: hex.EncodeToString(sum[:])}); err != nil {
		t.Fatal(err)
	}
	if err := zaptx.Append(root, plan.Tx, zaptx.Record{Phase: "granted", GrantHash: zaptx.GrantDigest(plan.Tx, begin, prepared)}); err != nil {
		t.Fatal(err)
	}
}

func activationDigest(t *testing.T, root, name string) string {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	delivery, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = delivery.Close() }()
	digest, err := zaptx.DigestPlanPath(delivery, name)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}
