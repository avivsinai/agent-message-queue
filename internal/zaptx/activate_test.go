//go:build darwin || linux

package zaptx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func TestActivateTwoRootsAndCrashResume(t *testing.T) {
	tx := strings.Repeat("1", 32)
	rootA := t.TempDir()
	rootB := t.TempDir()
	controlA := filepath.Join(t.TempDir(), "control-a")
	controlB := filepath.Join(t.TempDir(), "control-b")
	for _, root := range []string{rootA, rootB} {
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
	}
	kept := filepath.Join(rootA, "agents", "a", "inbox", "new")
	deleted := filepath.Join(rootA, "agents", "c", "inbox", "cur")
	replaced := filepath.Join(rootB, "agents", "b", "inbox", "cur")
	for path, content := range map[string]string{kept: "old-a", deleted: "delete-me", replaced: "old-b"} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "message"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	keptDigest := digestPlanForTest(t, rootA, "agents/a/inbox/new")
	deleteDigest := digestPlanForTest(t, rootA, "agents/c/inbox/cur")
	deleteDisplaced := filepath.Join("meta", "zap", tx, "displaced", "agents/c/inbox/cur")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(rootA, deleteDisplaced)), 0700); err != nil {
		t.Fatal(err)
	}
	entryB := PlanEntry{Op: "place", Target: "agents/b/inbox/cur", Stage: filepath.Join("meta", "zap", tx, "stage", "agents/b/inbox/cur"), Displaced: filepath.Join("meta", "zap", tx, "displaced", "agents/b/inbox/cur"), Prior: digestPlanForTest(t, rootB, "agents/b/inbox/cur")}
	stage := filepath.Join(rootB, entryB.Stage)
	if err := os.MkdirAll(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "message"), []byte("new-b"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(filepath.Join(rootB, entryB.Displaced)), 0700); err != nil {
		t.Fatal(err)
	}
	entryB.Final = digestPlanForTest(t, rootB, entryB.Stage)
	planA := Plan{Version: PlanVersion, Tx: tx, Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32), Epoch: 1, Entries: []PlanEntry{{Op: "keep", Target: "agents/a/inbox/new", Prior: keptDigest, Final: keptDigest}, {Op: "delete", Target: "agents/c/inbox/cur", Displaced: deleteDisplaced, Prior: deleteDigest, Final: "absent"}}, Worktrees: []PlanWorktree{}}
	planB := Plan{Version: PlanVersion, Tx: tx, Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32), Epoch: 1, Entries: []PlanEntry{entryB}, Worktrees: []PlanWorktree{}}
	preparedA := grantActivationRoot(t, rootA, controlA, "demo-a", planA)
	preparedB := grantActivationRoot(t, rootB, controlB, "demo-b", planB)

	for _, item := range []struct {
		name, kind string
		root       string
	}{{"base-entry", "entry", rootA}, {"child-entry", "entry", rootB}} {
		t.Run(item.name, func(t *testing.T) {
			crash := errors.New("crash after operation")
			options := ActivationOptions{AfterOp: func(kind string, index int) error {
				if kind == item.kind && (item.root == rootB && index == 0 || item.root == rootA && index == 1) {
					return crash
				}
				return nil
			}}
			if err := Activate(context.Background(), item.root, tx, options); !errors.Is(err, crash) {
				t.Fatalf("crash injection: %v", err)
			}
			options.AfterOp = nil
			if err := Activate(context.Background(), item.root, tx, options); err != nil {
				t.Fatal(err)
			}
			if err := Activate(context.Background(), item.root, tx, options); err != nil {
				t.Fatal(err)
			}
		})
	}
	if _, err := os.Stat(deleted); !os.IsNotExist(err) {
		t.Fatalf("deleted target still exists: %v", err)
	}
	removed, err := os.ReadFile(filepath.Join(rootA, deleteDisplaced, "message"))
	if err != nil || string(removed) != "delete-me" {
		t.Fatalf("deleted displacement: %q %v", removed, err)
	}
	data, err := os.ReadFile(filepath.Join(replaced, "message"))
	if err != nil || string(data) != "new-b" {
		t.Fatalf("replacement: %q %v", data, err)
	}
	displaced, err := os.ReadFile(filepath.Join(rootB, entryB.Displaced, "message"))
	if err != nil || string(displaced) != "old-b" {
		t.Fatalf("displaced: %q %v", displaced, err)
	}
	for _, item := range []struct {
		root, control, env string
		prepared           Prepared
	}{{rootA, controlA, "demo-a", preparedA}, {rootB, controlB, "demo-b", preparedB}} {
		begin := activationBegin(item.env)
		gate, _, err := zapgate.Status(item.root)
		if err != nil || gate.State != zapgate.StateOpen || gate.GrantHash != GrantDigest(tx, begin, item.prepared) {
			t.Fatalf("gate: %+v %v", gate, err)
		}
		view, err := Read(item.root, tx)
		if err != nil || view.Phase != "active" {
			t.Fatalf("active: %+v %v", view, err)
		}
		start, ok, err := TenureStart(item.root)
		if err != nil || !ok || start.IsZero() || start.Location() != time.UTC {
			t.Fatalf("active timestamp: %v %t %v", start, ok, err)
		}
	}
}

func TestActivateResumesDisplacedReplacement(t *testing.T) {
	tx := strings.Repeat("1", 32)
	root := t.TempDir()
	control := filepath.Join(t.TempDir(), "control")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "agents", "b", "inbox", "cur")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "message"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	entry := PlanEntry{Op: "place", Target: "agents/b/inbox/cur", Stage: filepath.Join("meta", "zap", tx, "stage", "agents/b/inbox/cur"), Displaced: filepath.Join("meta", "zap", tx, "displaced", "agents/b/inbox/cur"), Prior: digestPlanForTest(t, root, "agents/b/inbox/cur")}
	stage := filepath.Join(root, entry.Stage)
	if err := os.MkdirAll(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "message"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	entry.Final = digestPlanForTest(t, root, entry.Stage)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(root, entry.Displaced)), 0700); err != nil {
		t.Fatal(err)
	}
	plan := Plan{Version: PlanVersion, Tx: tx, Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32), Epoch: 1, Entries: []PlanEntry{entry}, Worktrees: []PlanWorktree{}}
	grantActivationRoot(t, root, control, "demo-displaced", plan)
	// Reproduce the observed review crash window: displacement completed, but
	// its parent sync and the staged rename did not.
	if err := os.Rename(target, filepath.Join(root, entry.Displaced)); err != nil {
		t.Fatal(err)
	}
	if err := Activate(context.Background(), root, tx, ActivationOptions{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(target, "message"))
	if err != nil || string(data) != "new" {
		t.Fatalf("resumed replacement: %q %v", data, err)
	}
	displaced, err := os.ReadFile(filepath.Join(root, entry.Displaced, "message"))
	if err != nil || string(displaced) != "old" {
		t.Fatalf("resumed displacement: %q %v", displaced, err)
	}
}

func TestActivateJournalCrashResume(t *testing.T) {
	tx := strings.Repeat("1", 32)
	root := t.TempDir()
	control := filepath.Join(t.TempDir(), "control")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(root, "agents", "a", "inbox", "new")
	if err := os.MkdirAll(kept, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kept, "message"), []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	digest := digestPlanForTest(t, root, "agents/a/inbox/new")
	plan := Plan{Version: PlanVersion, Tx: tx, Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32), Epoch: 1, Entries: []PlanEntry{{Op: "keep", Target: "agents/a/inbox/new", Prior: digest, Final: digest}}, Worktrees: []PlanWorktree{}}
	grantActivationRoot(t, root, control, "demo-journal", plan)
	received := filepath.Join(control, "receive-"+tx)
	if err := os.Mkdir(received, 0700); err != nil {
		t.Fatal(err)
	}
	crash := errors.New("crash after active record")
	options := ActivationOptions{AfterOp: func(kind string, _ int) error {
		if kind == "journal" {
			return crash
		}
		return nil
	}}
	if err := Activate(context.Background(), root, tx, options); !errors.Is(err, crash) {
		t.Fatalf("crash injection: %v", err)
	}
	gate, _, err := zapgate.Status(root)
	if err != nil || gate.State != zapgate.StateClosed {
		t.Fatalf("gate after active record: %+v %v", gate, err)
	}
	before, err := os.ReadFile(filepath.Join(control, "tx", tx+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Activate(context.Background(), root, tx, ActivationOptions{}); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(control, "tx", tx+".jsonl"))
	if err != nil || string(after) != string(before) {
		t.Fatal("closed-gate recovery changed active journal")
	}
	if err := Activate(context.Background(), root, tx, ActivationOptions{}); err != nil {
		t.Fatal(err)
	}
	replayed, err := os.ReadFile(filepath.Join(control, "tx", tx+".jsonl"))
	if err != nil || string(replayed) != string(before) {
		t.Fatal("open-gate replay changed active journal")
	}
	if _, err := os.Stat(received); !os.IsNotExist(err) {
		t.Fatalf("completed receive copy remains: %v", err)
	}
	// Recreate the offer to model a crash after gate opening but before removal.
	if err := os.Mkdir(received, 0700); err != nil {
		t.Fatal(err)
	}
	if err := Activate(context.Background(), root, tx, ActivationOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(received); !os.IsNotExist(err) {
		t.Fatalf("active replay left receive copy: %v", err)
	}
}

func activationBegin(env string) Begin {
	return Begin{Env: env, Role: Destination, SrcSlot: "a", DstSlot: "b", Peer: "peer", Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
}

func grantActivationRoot(t *testing.T, root, control, env string, plan Plan) Prepared {
	t.Helper()
	begin := activationBegin(env)
	if err := zapgate.SlotAdd(root, control, env, begin.local()); err != nil {
		t.Fatal(err)
	}
	hello := Hello{Proto: 1, Tx: plan.Tx, Env: begin.Env, Role: Source, SrcSlot: begin.SrcSlot, DstSlot: begin.DstSlot, Epoch: begin.Epoch, Predecessor: begin.Predecessor, Nonce: begin.Nonce}
	if err := Start(root, begin.Peer, hello, func(*fsq.DeliveryRoot) (Slot, History, error) {
		return Slot{Env: begin.Env, Local: begin.local(), Remote: begin.remote(), Peer: begin.Peer, Role: Destination}, History{GrantHash: begin.Predecessor}, nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := MarshalPlan(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(control, "plans"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(control, "plans", plan.Tx+".json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	prepared := Prepared{Tx: plan.Tx, Digest: plan.Digest, Nonce: plan.Nonce}
	if err := Append(root, plan.Tx, Record{Phase: "prepared", Digest: plan.Digest, Nonce: plan.Nonce, Plan: sha256Hex(raw)}); err != nil {
		t.Fatal(err)
	}
	if err := Append(root, plan.Tx, Record{Phase: "granted", GrantHash: GrantDigest(plan.Tx, begin, prepared)}); err != nil {
		t.Fatal(err)
	}
	return prepared
}

func digestPlanForTest(t *testing.T, root, name string) string {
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
	digest, err := DigestPlanPath(delivery, name)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func TestReviewStaleActivation(t *testing.T) {
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(fsq.EnsureRootDirs(root))
	tx := strings.Repeat("1", 32)
	plan := Plan{Version: PlanVersion, Tx: tx, Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32), Epoch: 1, Entries: []PlanEntry{}, Worktrees: []PlanWorktree{}}
	grantActivationRoot(t, root, filepath.Join(t.TempDir(), "control"), "demo", plan)
	must(Activate(t.Context(), root, tx, ActivationOptions{}))
	g, m, err := zapgate.Status(root)
	must(err)
	hist, err := NextHistory(root)
	must(err)
	next := strings.Repeat("4", 32)
	h := Hello{Proto: 1, Tx: next, Env: "demo", Role: Destination, SrcSlot: "b", DstSlot: "a", Epoch: 2, Predecessor: hist.GrantHash, Nonce: strings.Repeat("5", 32)}
	must(Start(root, "peer", h, func(*fsq.DeliveryRoot) (Slot, History, error) {
		return Slot{Env: "demo", Local: "b", Remote: "a", Peer: "peer", Role: Source}, hist, nil
	}))
	must(Append(root, next, Record{Phase: "fenced"}))
	must(FenceSource(m, next, g))
	before, _, err := zapgate.Status(root)
	must(err)
	result := Activate(t.Context(), root, tx, ActivationOptions{})
	after, _, err := zapgate.Status(root)
	must(err)
	if before != after || result == nil {
		t.Fatalf("old activation err=%v before=%+v after=%+v", result, before, after)
	}
}
