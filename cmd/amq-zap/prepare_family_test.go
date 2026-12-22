//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapworktree"
)

// TestRealPreparerTwoRootFamily exercises both roots of one exported family and
// its linked worktree. Expected identities come independently from the source
// archive and Git, rather than from the plan builder under test.
func TestRealPreparerTwoRootFamily(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sourceRoot := filepath.Join(base, "source-root")
	if err := fsq.EnsureRootDirs(sourceRoot); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{sourceRoot, filepath.Join(sourceRoot, "child")} {
		if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	message, err := (format.Message{Header: format.Header{ID: "one", From: "alice", To: []string{"bob"}, Thread: "work/test", Created: "2026-01-01T00:00:00Z"}, Body: "hi"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(sourceRoot, "agents/alice/outbox/sent/one.md"), message)
	put(t, filepath.Join(sourceRoot, "child/agents/alice/outbox/sent/one.md"), message)
	put(t, filepath.Join(sourceRoot, "meta/config.json"), []byte(`{"version":1,"created_utc":"2026-01-01T00:00:00Z","agents":["alice"]}`))
	if err := zapgate.SlotAdd(sourceRoot, filepath.Join(base, "source-control"), "proj", "local"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(sourceRoot); err != nil {
		t.Fatal(err)
	}
	rootArchive := filepath.Join(base, "source.tar")
	if _, err := offline("export", sourceRoot, rootArchive, ""); err != nil {
		t.Fatal(err)
	}

	srcRepo := filepath.Join(base, "source-repo")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", srcRepo},
		{"-C", srcRepo, "config", "user.email", "zap@example.invalid"},
		{"-C", srcRepo, "config", "user.name", "zap"},
		{"-C", srcRepo, "commit", "-qm", "init", "--allow-empty"},
		{"-C", srcRepo, "worktree", "add", "-b", "side", filepath.Join(base, "delta")},
	} {
		if out, err := zapTestGit(args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	worktreeArchive := filepath.Join(base, "worktree.tar")
	if code := run([]string{"worktree", "export", "--repo", srcRepo, "--worktree", filepath.Join(base, "delta"), worktreeArchive}); code != 0 {
		t.Fatalf("worktree export exit = %d", code)
	}
	rootBytes, err := os.ReadFile(rootArchive)
	if err != nil {
		t.Fatal(err)
	}
	worktreeBytes, err := os.ReadFile(worktreeArchive)
	if err != nil {
		t.Fatal(err)
	}
	incoming, _, err := zapstate.Read(bytes.NewReader(rootBytes), nil, zapstate.Classify)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := zapworktree.ZapReadWorktreeArtifact(worktreeArchive)
	if err != nil {
		t.Fatal(err)
	}
	var linked *zapworktree.ZapWorktreeEntry
	for i := range entries {
		if entries[i].Branch == "side" {
			linked = &entries[i]
			break
		}
	}
	if linked == nil {
		t.Fatal("linked source worktree missing")
	}
	contentDigest, err := zapworktree.DigestWorktreeFiles(*linked)
	if err != nil {
		t.Fatal(err)
	}

	var expectedRootEntries []zaptx.PlanEntry
	slot := destinationSlot(t)
	slot.Incarnation = "fedcba9876543210fedcba9876543210"
	slot.Env = "proj"
	slot.Workspace = filepath.Dir(slot.Root)
	put(t, filepath.Join(slot.Workspace, ".amq", "zap.json"), []byte(`{"version":1,"env":"proj","root":"root","sessions":[],"repositories":[{"id":"app","anchor":".","worktrees":["delta"]}],"seats":[],"tracker":{"kind":"none","remote":""}}`))
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", slot.Workspace},
		{"-C", slot.Workspace, "config", "user.email", "zap@example.invalid"},
		{"-C", slot.Workspace, "config", "user.name", "zap"},
		{"-C", slot.Workspace, "add", ".amq/zap.json"},
		{"-C", slot.Workspace, "commit", "-qm", "init", "--allow-empty"},
	} {
		if out, err := zapTestGit(args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := zapslot.Add(slot); err != nil {
		t.Fatal(err)
	}
	d := newDestination(context.Background(), slot)
	d.withPreparer(newRealPreparer(slot))
	sourceMarker, present, err := zapgate.LoadMarker(sourceRoot)
	if err != nil || !present {
		t.Fatalf("source marker: present=%v err=%v", present, err)
	}
	hello := zaptx.Hello{Proto: 1, Env: slot.Env, Role: zaptx.Source, Tx: "00112233445566778899aabbccddeeff", SrcSlot: sourceMarker.Incarnation, DstSlot: slot.Incarnation, Epoch: 1, Predecessor: string(bytes.Repeat([]byte("0"), 64)), Nonce: "ffeeddccbbaa99887766554433221100", Versions: versions()}
	if err := d.AuthorizeHello(slot.PeerHostID, hello); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	id := prepareIdentity{Tx: hello.Tx, Digest: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Nonce: hello.Nonce, Epoch: 1}
	staging := filepath.Join(slot.Control, "receive-"+id.Tx)
	if err := os.MkdirAll(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(staging, "artifact-root"), rootBytes)
	put(t, filepath.Join(staging, "artifact-repo-0"), worktreeBytes)
	bindings := []zaptx.WorktreeBinding{{EntryID: linked.ID, Path: "delta"}}
	digest, err := newRealPreparer(slot).Prepare(context.Background(), id, staging, []zaptx.Artifact{{Name: "root"}, {Name: "repo-0", RepoID: "app", Worktrees: bindings}})
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(slot.Root, "agents/alice/outbox/sent")); err != nil || !info.IsDir() {
		t.Fatalf("preparer did not create the destination parent: %v", err)
	}
	planFile, err := os.Open(filepath.Join(slot.Control, "plans", id.Tx+".json"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := zaptx.ReadPlan(planFile, 16<<20)
	_ = planFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := zaptx.MarshalPlan(plan)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(canonical)
	if digest != hex.EncodeToString(sum[:]) {
		t.Fatalf("returned plan digest does not match canonical bytes")
	}
	b, err := fsq.OpenDeliveryRoot(slot.Root, mustSnapshot(t, slot.Root))
	if err != nil {
		t.Fatal(err)
	}
	for _, incomingEntry := range incoming.Entries {
		target := incomingEntry.Path
		if incomingEntry.Root != "base" {
			target = strings.TrimPrefix(incomingEntry.Root, "session/") + "/" + target
		}
		stage := filepath.Join("meta", "zap", id.Tx, "stage", target)
		final, err := zaptx.DigestPlanPath(b, stage)
		if err != nil {
			_ = b.Close()
			t.Fatal(err)
		}
		expectedRootEntries = append(expectedRootEntries, zaptx.PlanEntry{Target: target, Stage: stage, Prior: "absent", Final: final, Op: "place"})
	}
	_ = b.Close()
	var worktreePlan *zaptx.PlanWorktree
	for i := range plan.Worktrees {
		if plan.Worktrees[i].Branch == "side" {
			worktreePlan = &plan.Worktrees[i]
			break
		}
	}
	if worktreePlan == nil {
		t.Fatal("prepared plan has no linked worktree")
	}
	sort.Slice(expectedRootEntries, func(i, j int) bool { return expectedRootEntries[i].Target < expectedRootEntries[j].Target })
	actualRootEntries := plan.Entries
	sort.Slice(actualRootEntries, func(i, j int) bool { return actualRootEntries[i].Target < actualRootEntries[j].Target })
	if !reflect.DeepEqual(actualRootEntries, expectedRootEntries) {
		t.Fatalf("root plans differ\nwant: %s\ngot:  %s", encoded(t, expectedRootEntries), encoded(t, actualRootEntries))
	}
	if worktreePlan.PriorContentDigest != "absent" || worktreePlan.PriorIndexDigest != "absent" || worktreePlan.BranchOld != "absent" || worktreePlan.Head != linked.HeadOID || worktreePlan.FinalContentDigest != contentDigest || worktreePlan.FinalIndexDigest != linked.IndexTree {
		t.Fatalf("worktree identity differs: %+v", *worktreePlan)
	}
	stagedContent, stagedIndex, err := zapworktree.ZapInspectWorktreeAgainst(context.Background(), worktreePlan.Stage, linked.IndexTree, linked.IndexTree)
	if err != nil {
		t.Fatal(err)
	}
	if stagedContent != contentDigest || stagedIndex != linked.IndexTree {
		t.Fatalf("staged identity %q/%q != expected %q/%q", stagedContent, stagedIndex, contentDigest, linked.IndexTree)
	}
	var expectedWorktrees []zaptx.PlanWorktree
	for _, entry := range entries {
		content, err := zapworktree.DigestWorktreeFiles(entry)
		if err != nil {
			t.Fatal(err)
		}
		var actual *zaptx.PlanWorktree
		for i := range plan.Worktrees {
			if plan.Worktrees[i].Head == entry.HeadOID && plan.Worktrees[i].Branch == entry.Branch {
				actual = &plan.Worktrees[i]
				break
			}
		}
		if actual == nil {
			t.Fatalf("no plan for exported worktree %+v", entry)
		}
		common, err := zapworktree.ZapGitCommonDir(context.Background(), actual.Stage)
		if err != nil {
			t.Fatal(err)
		}
		expectedWorktrees = append(expectedWorktrees, zaptx.PlanWorktree{
			AdminDir: "", Branch: entry.Branch, BranchOld: "absent", CommonDir: "", PriorHead: "absent", PriorBranch: "",
			Displaced: "", FinalAdminDir: zapworktree.ZapWorktreeAdminDir(actual.Stage), FinalCommonDir: common,
			FinalContentDigest: content, FinalIndexDigest: entry.IndexTree, Head: entry.HeadOID,
			PriorContentDigest: "absent", PriorIndexDigest: "absent", Stage: actual.Stage,
			Target: filepath.Join(slot.Workspace, "delta"),
		})
	}
	sort.Slice(expectedWorktrees, func(i, j int) bool { return expectedWorktrees[i].Target < expectedWorktrees[j].Target })
	expectedPlan := zaptx.Plan{Digest: id.Digest, Entries: expectedRootEntries, Epoch: id.Epoch, Nonce: id.Nonce, Tx: id.Tx, Version: zaptx.PlanVersion, Worktrees: expectedWorktrees}
	expectedPlan.Mailboxes = []zaptx.PlanMailbox{{Agent: "alice"}, {Agent: "alice", Session: "child"}}
	expectedBytes, err := zaptx.MarshalPlan(expectedPlan)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(canonical, expectedBytes) {
		t.Fatalf("canonical plan differs\nwant: %s\ngot:  %s", expectedBytes, canonical)
	}
}

func mustSnapshot(t *testing.T, root string) fsq.DeliveryRootIdentity {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

func TestPrepareEmptySelectionStillValidatesScope(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	slot := destinationSlot(t)
	slot.Workspace = dir
	slot.Root = filepath.Join(dir, "queue")
	put(t, filepath.Join(dir, ".amq", "zap.json"), []byte(`{"version":1,"env":"`+slot.Env+`","root":"queue","sessions":[],"repositories":[{"id":"app","anchor":".","worktrees":["delta"]}],"seats":[],"tracker":{"kind":"none","remote":""}}`))
	for _, args := range [][]string{{"init", "-q"}, {"add", ".amq/zap.json"}, {"-c", "user.name=Fixture", "-c", "user.email=test@example.invalid", "commit", "-qm", "scope"}} {
		_, err := zapTestGit(append([]string{"-C", dir}, args...)...)
		mustOK(t, err)
	}
	if _, err := newRealPreparer(slot).buildWorktreePlans(context.Background(), prepareIdentity{Tx: "00112233445566778899aabbccddeeff"}, t.TempDir(), nil, nil); err == nil {
		t.Fatal("accepted an empty selection despite the declared worktree")
	}
}
