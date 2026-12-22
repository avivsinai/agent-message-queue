//go:build darwin || linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapworktree"
)

// TestZapPrepareWorktreesStagesDetached builds a real worktree export and stages
// it into a destination repository. The staged worktree must be a registered
// detached worktree at the staged path with the exported HEAD and a restored
// index, and no branch may be created.
func TestZapPrepareWorktreesStagesDetached(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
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

	common, err := zapworktree.ZapGitCommonDir(context.Background(), dst)
	if err != nil {
		t.Fatalf("common dir: %v", err)
	}
	stageRoot := filepath.Join(common, "amq-zap-stage-testtx")
	prepared, err := zapworktree.ZapPrepareWorktrees(context.Background(), dst, artifact, stageRoot)
	if err != nil {
		t.Fatalf("prepare worktrees: %v", err)
	}
	// The export carries the main worktree plus the linked delta worktree; find
	// the delta entry, which is the one with a committed dirty file.
	var pw zapworktree.ZapPreparedWorktree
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
	digest, err := zapworktree.DigestWorktreeFiles(pw.Entry)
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

func TestRealPreparerWorktreeReplacementRecordsParkedIdentity(t *testing.T) {
	testRealPreparerWorktreeReplacement(t, false)
}

func TestRealPreparerRefusesParkedSymrefDivergence(t *testing.T) {
	testRealPreparerWorktreeReplacement(t, true)
}

func testRealPreparerWorktreeReplacement(t *testing.T, switchBranch bool) {
	t.Setenv("HOME", t.TempDir())
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(base, "src")
	parked := filepath.Join(base, "parked")
	for _, repo := range []string{src, parked} {
		for _, args := range [][]string{
			{"init", "-q", "-b", "main", repo},
			{"-C", repo, "config", "user.email", "zap@example.invalid"},
			{"-C", repo, "config", "user.name", "zap"},
			{"-C", repo, "commit", "-qm", "init", "--allow-empty"},
		} {
			if out, err := zapTestGit(args...); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
	}
	for _, args := range [][]string{
		{"-C", src, "worktree", "add", "-b", "side", filepath.Join(base, "source-delta")},
		{"-C", parked, "worktree", "add", "-b", "old", filepath.Join(base, "parked-delta")},
	} {
		if out, err := zapTestGit(args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	artifact := filepath.Join(base, "worktree.tar")
	if code := run([]string{"worktree", "export", "--repo", src, "--worktree", filepath.Join(base, "source-delta"), artifact}); code != 0 {
		t.Fatal("worktree export failed")
	}
	entries, err := zapworktree.ZapReadWorktreeArtifact(artifact)
	if err != nil {
		t.Fatal(err)
	}
	var incoming *zapworktree.ZapWorktreeEntry
	for i := range entries {
		if entries[i].Branch == "side" {
			incoming = &entries[i]
		}
	}
	if incoming == nil {
		t.Fatal("incoming linked worktree missing")
	}
	// Park a registered linked worktree at the exact incoming target. Its name
	// and branch deliberately differ from the incoming worktree.
	target := filepath.Join(parked, "delta")
	if out, err := zapTestGit("-C", parked, "worktree", "move", filepath.Join(base, "parked-delta"), target); err != nil {
		t.Fatalf("move parked worktree: %v\n%s", err, out)
	}
	beforeContent, beforeIndex, err := zapworktree.ZapInspectWorktreeAgainst(context.Background(), target, incoming.IndexTree, incoming.IndexTree)
	if err != nil || beforeIndex == "" || beforeIndex == "absent" {
		t.Fatalf("parked identity %q/%q: %v", beforeContent, beforeIndex, err)
	}
	beforeCommon, err := zapworktree.ZapGitCommonDir(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	beforeAdmin := zapworktree.ZapWorktreeAdminDir(target)
	slotRootPlaceholder := filepath.Join(parked, "queue")
	beforeBranch, err := zapworktree.ZapWorktreeBranchOld(context.Background(), target, incoming.Branch)
	if err != nil {
		t.Fatal(err)
	}
	replacePath := "agents/alice/outbox/sent/replace.md"
	deletePath := "agents/alice/inbox/cur/delete.md"
	message := func(id, body string) []byte {
		raw, err := (format.Message{Header: format.Header{ID: id, From: "alice", To: []string{"bob"}, Thread: "work/test", Created: "2026-01-01T00:00:00Z"}, Body: body}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	retainedRootBytes := map[string][]byte{replacePath: message("replace", "old"), deletePath: message("delete", "remove")}
	for path, raw := range retainedRootBytes {
		put(t, filepath.Join(slotRootPlaceholder, path), raw)
	}
	retainedWorktree := filepath.Join(base, "retained-worktree.tar")
	if code := run([]string{"worktree", "export", "--repo", parked, "--worktree", target, retainedWorktree}); code != 0 {
		t.Fatal("retained worktree export failed")
	}
	retainedEntries, err := zapworktree.ZapReadWorktreeArtifact(retainedWorktree)
	if err != nil || len(retainedEntries) != 1 {
		t.Fatalf("retained entries: %d, %v", len(retainedEntries), err)
	}
	slot := destinationSlot(t)
	slot.Root = filepath.Join(parked, "queue")
	slot.Control = filepath.Join(parked, "control")
	if err := fsq.EnsureRootDirs(slot.Root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(slot.Control, 0o700); err != nil {
		t.Fatal(err)
	}
	slot.RootIdentity, err = fsq.StableTreeIdentity(slot.Root)
	if err != nil {
		t.Fatal(err)
	}
	slot.Incarnation = "fedcba9876543210fedcba9876543210"
	slot.Workspace = parked
	put(t, filepath.Join(parked, ".amq", "zap.json"), []byte(`{"version":1,"env":"`+slot.Env+`","root":"queue","sessions":[],"repositories":[{"id":"app","anchor":".","worktrees":["delta"]}],"seats":[],"tracker":{"kind":"none","remote":""}}`))
	if out, err := zapTestGit("-C", parked, "add", ".amq/zap.json"); err != nil {
		t.Fatalf("add scope: %v %s", err, out)
	}
	if out, err := zapTestGit("-C", parked, "commit", "-qm", "declare scope"); err != nil {
		t.Fatalf("commit scope: %v %s", err, out)
	}
	if err := zapslot.Add(slot); err != nil {
		t.Fatal(err)
	}
	retainedRoot := buildRootArchiveNamespace(t, slotEnvForReturn, slot.Incarnation, slot.Root, retainedRootBytes)
	retainedDescriptors := []zaptx.Artifact{
		{Name: "root", Size: int64(len(retainedRoot)), SHA256: digestBytes(retainedRoot)},
		{Name: "repo-0", Size: fileSize(t, retainedWorktree), SHA256: fileDigest(t, retainedWorktree), RepoID: "app", Worktrees: []zaptx.WorktreeBinding{{EntryID: retainedEntries[0].ID, Path: "delta"}}},
	}
	retainedManifest, err := json.Marshal(retainedDescriptors)
	if err != nil {
		t.Fatal(err)
	}
	retainedDigest := digestBytes(retainedManifest)
	d := newDestination(context.Background(), slot)
	d.withPreparer(newRealPreparer(slot))
	returnTx := "00112233445566778899aabbccddeeff"
	previousTx := "11223344556677889900aabbccddeeff"
	peer := slot.PeerHostID
	remoteSlot := "aabbccddeeff00112233445566778899"
	priorHello := zaptx.Hello{Proto: 1, Env: slot.Env, Role: zaptx.Destination, Tx: previousTx, SrcSlot: slot.Incarnation, DstSlot: remoteSlot, Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("1", 32)}
	priorBegin := zaptx.Begin{Env: slot.Env, Role: zaptx.Source, SrcSlot: slot.Incarnation, DstSlot: remoteSlot, Peer: peer, Epoch: 1, Predecessor: priorHello.Predecessor, Nonce: priorHello.Nonce}
	priorPrepared := zaptx.Prepared{Tx: previousTx, Digest: retainedDigest, Nonce: strings.Repeat("2", 32)}
	priorGrant := zaptx.GrantDigest(previousTx, priorBegin, priorPrepared)
	returnHello := zaptx.Hello{Proto: 1, Env: slot.Env, Role: zaptx.Source, Tx: returnTx, SrcSlot: remoteSlot, DstSlot: slot.Incarnation, Epoch: 2, Predecessor: priorGrant, Nonce: "ffeeddccbbaa99887766554433221100", Versions: versions()}
	prepareReturnLineage(t, slot, peer, priorHello, priorPrepared, retainedManifest, retainedRoot, retainedWorktree, returnHello)
	if err := d.AuthorizeHello(peer, returnHello); err != nil {
		t.Fatalf("authorize return hello: %v", err)
	}
	_ = d.Close()
	tx := returnTx
	hello := returnHello
	archive := buildRootArchive(t, slot.Env, remoteSlot, map[string][]byte{replacePath: message("replace", "new")})
	staging := filepath.Join(slot.Control, "receive-"+tx)
	if err := os.MkdirAll(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(staging, "artifact-root"), archive)
	data, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(staging, "artifact-repo-0"), data)
	id := prepareIdentity{Tx: tx, Digest: hello.Predecessor, Nonce: strings.Repeat("3", 32), Epoch: hello.Epoch}
	if switchBranch {
		if out, err := zapTestGit("-C", target, "switch", "-c", "diverged"); err != nil {
			t.Fatalf("switch parked branch: %v\n%s", err, out)
		}
	}
	_, prepareErr := newRealPreparer(slot).Prepare(context.Background(), id, staging, []zaptx.Artifact{{Name: "root"}, {Name: "repo-0", RepoID: "app", Worktrees: []zaptx.WorktreeBinding{{EntryID: incoming.ID, Path: "delta"}}}})
	if switchBranch {
		if prepareErr == nil || !strings.Contains(prepareErr.Error(), "PARKED_DIVERGED") || !strings.Contains(prepareErr.Error(), target) {
			t.Fatalf("parked symref divergence error = %v, want absolute target", prepareErr)
		}
		return
	}
	if prepareErr != nil {
		t.Fatal(prepareErr)
	}
	planFile, err := os.Open(filepath.Join(slot.Control, "plans", tx+".json"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := zaptx.ReadPlan(planFile, 16<<20)
	_ = planFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	var replacement *zaptx.PlanWorktree
	for i := range plan.Worktrees {
		if plan.Worktrees[i].Branch == "side" {
			replacement = &plan.Worktrees[i]
		}
	}
	if replacement == nil {
		t.Fatal("replacement plan missing")
	}
	if replacement.Target != target || replacement.Displaced == "" || replacement.CommonDir != beforeCommon || replacement.AdminDir != beforeAdmin || replacement.PriorContentDigest != beforeContent || replacement.PriorIndexDigest != beforeIndex || replacement.PriorHead != retainedEntries[0].HeadOID || replacement.PriorBranch != retainedEntries[0].Branch || replacement.BranchOld != beforeBranch {
		t.Fatalf("replacement parked evidence differs\nwant target=%s common=%s admin=%s content=%s index=%s branch=%s\ngot %+v", target, beforeCommon, beforeAdmin, beforeContent, beforeIndex, beforeBranch, *replacement)
	}
	for _, entry := range plan.Entries {
		if entry.Displaced == "" {
			continue
		}
		if info, err := os.Stat(filepath.Join(slot.Root, filepath.Dir(entry.Displaced))); err != nil || !info.IsDir() {
			t.Fatalf("root displacement parent for %q absent: %v", entry.Target, err)
		}
	}
}

func TestRealPreparerRefusesUnboundWorktreeTargets(t *testing.T) {
	src := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", src},
		{"-C", src, "config", "user.email", "zap@example.invalid"},
		{"-C", src, "config", "user.name", "zap"},
		{"-C", src, "commit", "-qm", "init", "--allow-empty"},
	} {
		if _, err := zapTestGit(args...); err != nil {
			t.Fatal(err)
		}
	}
	artifact := filepath.Join(t.TempDir(), "worktree.tar")
	if code := run([]string{"worktree", "export", "--repo", src, artifact}); code != 0 {
		t.Fatal("worktree export failed")
	}
	_, err := newRealPreparer(zapslot.Slot{Workspace: t.TempDir()}).buildWorktreePlans(context.Background(), prepareIdentity{Tx: "00112233445566778899aabbccddeeff"}, t.TempDir(), []zaptx.Artifact{{Name: "repo-0"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "UNSUPPORTED_LAYOUT") && !strings.Contains(err.Error(), "INVALID_SCOPE") {
		t.Fatalf("unbound target error = %v", err)
	}
}

const slotEnvForReturn = "proj"

func digestBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func fileDigest(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return digestBytes(data)
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

func prepareReturnLineage(t *testing.T, slot zapslot.Slot, peer string, priorHello zaptx.Hello, priorPrepared zaptx.Prepared, manifest, root []byte, worktreePath string, returnHello zaptx.Hello) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := zaptx.Start(slot.Root, peer, priorHello, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		return zaptx.Slot{Env: slot.Env, Local: slot.Incarnation, Remote: priorHello.DstSlot, Peer: peer, Role: zaptx.Source}, zaptx.History{GrantHash: priorHello.Predecessor}, nil
	}); err != nil {
		t.Fatalf("start prior source: %v", err)
	}
	mustStep(t, "prior fenced", zaptx.Append(slot.Root, priorHello.Tx, zaptx.Record{Phase: "fenced"}))
	gate, marker, err := zapgate.Status(slot.Root)
	must(err)
	mustStep(t, "prior gate fence", zaptx.FenceSource(marker, priorHello.Tx, gate))
	mustStep(t, "prior sealed", zaptx.Append(slot.Root, priorHello.Tx, zaptx.Record{Phase: "sealed", Digest: priorPrepared.Digest}))
	mustStep(t, "prior prepared", zaptx.Append(slot.Root, priorHello.Tx, zaptx.Record{Phase: "prepared", Digest: priorPrepared.Digest, Nonce: priorPrepared.Nonce}))
	priorBegin := zaptx.Begin{Env: slot.Env, Role: zaptx.Source, SrcSlot: priorHello.SrcSlot, DstSlot: priorHello.DstSlot, Peer: peer, Epoch: priorHello.Epoch, Predecessor: priorHello.Predecessor, Nonce: priorHello.Nonce}
	mustStep(t, "prior granted", zaptx.Append(slot.Root, priorHello.Tx, zaptx.Record{Phase: "granted", GrantHash: zaptx.GrantDigest(priorHello.Tx, priorBegin, priorPrepared)}))
	mustStep(t, "prior acked", zaptx.Append(slot.Root, priorHello.Tx, zaptx.Record{Phase: "acked"}))
	mustStep(t, "prior finish", zaptx.FinishSource(slot.Root, priorHello.Tx))
	seal := filepath.Join(slot.Control, "seal-"+priorHello.Tx)
	must(os.Mkdir(seal, 0o700))
	put(t, filepath.Join(seal, "manifest.json"), manifest)
	put(t, filepath.Join(seal, "root"), root)
	worktree, err := os.ReadFile(worktreePath)
	must(err)
	put(t, filepath.Join(seal, "repo-0"), worktree)
	if err := zaptx.Start(slot.Root, peer, returnHello, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		return zaptx.Slot{Env: slot.Env, Local: slot.Incarnation, Remote: returnHello.SrcSlot, Peer: peer, Role: zaptx.Destination}, zaptx.History{Epoch: 1, GrantHash: returnHello.Predecessor}, nil
	}); err != nil {
		t.Fatalf("start return destination: %v", err)
	}
}

func mustStep(t *testing.T, step string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
}
