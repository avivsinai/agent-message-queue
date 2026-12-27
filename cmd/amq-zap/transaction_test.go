//go:build darwin || linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// TestZapSlotLifecycle exercises registration through the real command
// boundary. Removal retains the root binding and leaves an empty JSON list.
func TestZapSlotLifecycle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	root, workspace := filepath.Join(dir, "queue"), filepath.Join(dir, "workspace")
	mustOK(t, fsq.EnsureRootDirs(root))
	mustOK(t, os.Mkdir(workspace, 0700))
	args := []string{"slot", "add", "demo", "--root", root, "--workspace", workspace,
		"--control", filepath.Join(dir, "control"), "--peer", "remote", "--json"}
	if code := run(args); code != 0 {
		t.Fatalf("slot add: exit %d", code)
	}
	list := func() []zapslot.Slot {
		out, err := os.CreateTemp(t.TempDir(), "slots")
		mustOK(t, err)
		stdout := os.Stdout
		os.Stdout = out
		code := run([]string{"slot", "list", "--json"})
		os.Stdout = stdout
		mustOK(t, out.Close())
		var listed []zapslot.Slot
		raw, err := os.ReadFile(out.Name())
		mustOK(t, err)
		mustOK(t, json.Unmarshal(raw, &listed))
		if code != 0 {
			t.Fatalf("slot list: exit %d, %s", code, raw)
		}
		return listed
	}
	listed := list()
	if len(listed) != 1 || listed[0].Env != "demo" || listed[0].Root != root || listed[0].PeerHostID != "remote" {
		t.Fatalf("unexpected slots %+v", listed)
	}
	// Review of agent-message-queue-jhy6: the same folder had two spellings in command output.
	alias := filepath.Join(dir, "QUEUE")
	if _, err := os.Stat(alias); os.IsNotExist(err) {
		alias = root + "/."
	}
	for _, op := range []string{"pause", "status", "resume"} {
		code, text := runPrinted(t, op, "--root", alias, "--json")
		var result slotResult
		mustOK(t, json.Unmarshal([]byte(text), &result))
		if code != 0 || result.Root != root {
			t.Errorf("%s --json: exit %d, root %q, want %q", op, code, result.Root, root)
		}
	}
	for _, op := range []string{"pause", "status", "resume"} {
		if code, text := runPrinted(t, op, "--root", alias); code != 0 || !strings.Contains(text, "root "+root+" ") {
			t.Errorf("%s: exit %d, want root %q in %q", op, code, root, text)
		}
	}
	if code := run([]string{"slot", "remove", "demo", "--json"}); code != 0 {
		t.Fatalf("slot remove: exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(root, "meta", zapgate.MarkerName)); err != nil {
		t.Fatalf("slot remove removed the binding: %v", err)
	}
	if listed := list(); listed == nil || len(listed) != 0 {
		t.Fatalf("empty slot list = %#v, want non-nil empty slice", listed)
	}
	// Review of agent-message-queue-e4g4: only "file does not exist" showed.
	if code, text := runPrinted(t, "recover", "--slot", "demo", strings.Repeat("1", 32), "--json"); code != exitcode.ExitActionRequired || !strings.Contains(text, "project demo is not registered on this computer") || !strings.Contains(text, "run amq-zap slot list") {
		t.Fatalf("recover of a removed slot: exit %d, %s", code, text)
	}
	// Regression from the review of agent-message-queue-xn04: slot add made an
	// empty folder in the place of a lost control folder.
	mustOK(t, os.RemoveAll(filepath.Join(dir, "control")))
	if code := run(args); code == 0 {
		t.Fatal("slot add accepted a lost control folder")
	}
	if _, err := os.Lstat(filepath.Join(dir, "control")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("slot add created the lost control folder: %v", err)
	}
}

func TestZapSlotInterruptedPublicationRetriesThroughCLI(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	root, workspace, control := filepath.Join(dir, "queue"), filepath.Join(dir, "workspace"), filepath.Join(dir, "control")
	mustOK(t, fsq.EnsureRootDirs(root))
	mustOK(t, os.Mkdir(workspace, 0700))
	identity, err := fsq.StableTreeIdentity(root)
	mustOK(t, err)
	stored := zapslot.Slot{Version: 1, Env: "demo", Root: root, RootIdentity: identity,
		Workspace: workspace, Control: control, PeerHostID: "remote", Incarnation: strings.Repeat("a", 32), Created: time.Now().UTC()}
	// The durable pre-commit records remain when host-index publication fails.
	raw, err := json.Marshal(stored)
	mustOK(t, err)
	_, err = fsq.WriteStateFile(control, zapslot.SlotFilename, raw, 0600)
	mustOK(t, err)
	marker, err := json.Marshal(zapgate.Marker{Env: stored.Env, Incarnation: stored.Incarnation, Control: control, RootPath: root, RootToken: identity})
	mustOK(t, err)
	mustOK(t, os.WriteFile(zapgate.BindingPath(root), marker, 0600))
	gate, err := json.Marshal(zapgate.Gate{State: zapgate.StateOpen, Env: stored.Env, Incarnation: stored.Incarnation})
	mustOK(t, err)
	mustOK(t, os.WriteFile(filepath.Join(control, zapgate.GateName), gate, 0600))
	if _, err := zapslot.Load(stored.Env); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("interrupted registry is visible: %v", err)
	}
	args := []string{"slot", "add", stored.Env, "--root", root, "--workspace", workspace,
		"--control", control, "--peer", stored.PeerHostID, "--json"}
	// run emits the committed durable record, not the fresh retry inputs.
	out, err := os.CreateTemp(t.TempDir(), "slot")
	mustOK(t, err)
	stdout := os.Stdout
	os.Stdout = out
	code := run(args)
	os.Stdout = stdout
	mustOK(t, out.Close())
	printed, err := os.ReadFile(out.Name())
	mustOK(t, err)
	if code != 0 {
		t.Fatalf("interrupted CLI retry: exit %d, output %s", code, printed)
	}
	var got zapslot.Slot
	mustOK(t, json.Unmarshal(printed, &got))
	if got != stored {
		t.Fatalf("CLI output = %+v; stored = %+v", got, stored)
	}
	got, err = zapslot.Load(stored.Env)
	if err != nil || got != stored {
		t.Fatalf("CLI retry = %+v, %v; stored = %+v", got, err, stored)
	}
}

func TestRecoverActivatesGrantedDestination(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	local := strings.Repeat("a", 32)
	root, control := filepath.Join(dir, "queue"), filepath.Join(dir, "control")
	mustOK(t, fsq.EnsureRootDirs(root))
	mustOK(t, zapgate.SlotAdd(root, control, "demo-recover", local))
	token, err := fsq.StableTreeIdentity(root)
	mustOK(t, err)
	s := zapslot.Slot{Version: 1, Env: "demo-recover", Root: root, RootIdentity: token, Workspace: dir, Control: control,
		PeerHostID: "peer", Incarnation: local, Created: time.Now().UTC()}
	mustOK(t, zapslot.Add(s))
	tx := strings.Repeat("1", 32)
	kept := filepath.Join(root, "agents", "a", "inbox", "new")
	mustOK(t, os.MkdirAll(kept, 0700))
	mustOK(t, os.WriteFile(filepath.Join(kept, "message"), []byte("kept"), 0600))
	identity, err := fsq.SnapshotDeliveryRoot(root)
	mustOK(t, err)
	delivery, err := fsq.OpenDeliveryRoot(root, identity)
	mustOK(t, err)
	digest, err := zaptx.DigestPlanPath(delivery, "agents/a/inbox/new")
	mustOK(t, err)
	mustOK(t, delivery.Close())
	plan := zaptx.Plan{Version: zaptx.PlanVersion, Tx: tx, Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32), Epoch: 1, Entries: []zaptx.PlanEntry{{Op: "keep", Target: "agents/a/inbox/new", Prior: digest, Final: digest}}, Worktrees: []zaptx.PlanWorktree{}}
	raw, err := zaptx.MarshalPlan(plan)
	mustOK(t, err)
	mustOK(t, os.MkdirAll(filepath.Join(control, "plans"), 0700))
	mustOK(t, os.WriteFile(filepath.Join(control, "plans", tx+".json"), raw, 0600))
	begin := zaptx.Begin{Env: "demo-recover", Role: zaptx.Destination, SrcSlot: "remote", DstSlot: local, Peer: "peer", Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
	hello := zaptx.Hello{Proto: 1, Tx: tx, Env: begin.Env, Role: zaptx.Source, SrcSlot: begin.SrcSlot, DstSlot: begin.DstSlot, Epoch: 1, Predecessor: begin.Predecessor, Nonce: begin.Nonce}
	mustOK(t, zaptx.Start(root, begin.Peer, hello, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		return zaptx.Slot{Env: begin.Env, Local: begin.DstSlot, Remote: begin.SrcSlot, Role: zaptx.Destination, Peer: begin.Peer}, zaptx.History{GrantHash: begin.Predecessor}, nil
	}))
	prepared := zaptx.Prepared{Tx: tx, Digest: plan.Digest, Nonce: plan.Nonce}
	sum := sha256.Sum256(raw)
	mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "prepared", Digest: plan.Digest, Nonce: plan.Nonce, Plan: hex.EncodeToString(sum[:])}))
	mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "granted", GrantHash: zaptx.GrantDigest(tx, begin, prepared)}))
	out, err := os.CreateTemp(t.TempDir(), "recover")
	mustOK(t, err)
	stdout := os.Stdout
	os.Stdout = out
	code := zapRunInspection("recover", []string{"--slot", "demo-recover", tx}, true)
	os.Stdout = stdout
	mustOK(t, out.Close())
	printed, err := os.ReadFile(out.Name())
	mustOK(t, err)
	if code != 0 {
		t.Fatalf("recover exit %d: %s", code, printed)
	}
	view, err := zaptx.Read(root, tx)
	mustOK(t, err)
	gate, _, err := zapgate.Status(root)
	mustOK(t, err)
	if view.Phase != "active" || gate.State != zapgate.StateOpen {
		t.Fatalf("recover: phase=%s gate=%s output=%s", view.Phase, gate.State, printed)
	}
	// Regression from the review of agent-message-queue-xn04: the refusal told
	// the user to remove the slot and add it with a peer that slot add refuses.
	s.PeerHostID = "elsewhere"
	if err := zapslot.Add(s); !errors.Is(err, zapslot.ErrExists) || !strings.Contains(err.Error(), "the peer stays peer") || strings.Contains(err.Error(), "elsewhere") {
		t.Fatalf("add with another peer after a transfer: %v", err)
	}
}

func TestAbortRefusalDirectsInspectionToStatus(t *testing.T) {
	dir := t.TempDir()
	root, control := filepath.Join(dir, "queue"), filepath.Join(dir, "control")
	mustOK(t, fsq.EnsureRootDirs(root))
	mustOK(t, zapgate.SlotAdd(root, control, "demo", "local"))
	tx := strings.Repeat("1", 32)
	h := zaptx.Hello{Proto: 1, Tx: tx, Env: "demo", SrcSlot: "local", DstSlot: "remote", Role: zaptx.Destination,
		Epoch: 1, Predecessor: strings.Repeat("a", 64), Nonce: strings.Repeat("b", 32)}
	mustOK(t, zaptx.Start(root, "peer", h, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		return zaptx.Slot{Env: "demo", Local: "local", Remote: "remote", Role: zaptx.Source, Peer: "peer"}, zaptx.History{GrantHash: h.Predecessor}, nil
	}))
	gate, marker, err := zapgate.Status(root)
	mustOK(t, err)
	mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "fenced"}))
	mustOK(t, zaptx.FenceSource(marker, tx, gate))
	mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "sealed", Digest: strings.Repeat("d", 64)}))
	prepared := zaptx.Prepared{Tx: tx, Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32)}
	mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "prepared", Digest: prepared.Digest, Nonce: prepared.Nonce}))
	begin := zaptx.Begin{Env: h.Env, Role: zaptx.Source, SrcSlot: h.SrcSlot, DstSlot: h.DstSlot, Peer: "peer", Epoch: h.Epoch, Predecessor: h.Predecessor, Nonce: h.Nonce}
	mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "granted", GrantHash: zaptx.GrantDigest(tx, begin, prepared)}))
	out, err := os.CreateTemp(t.TempDir(), "advice")
	mustOK(t, err)
	stderr := os.Stderr
	os.Stderr = out
	// Regression: agent-message-queue-e4g4. A relative root matched no slot.
	t.Chdir(dir)
	code := zapRunInspection("abort", []string{"--root", "queue", tx}, false)
	os.Stderr = stderr
	mustOK(t, out.Close())
	advice, err := os.ReadFile(out.Name())
	mustOK(t, err)
	want := "amq-zap status --root " + hookfile.ShellQuote(marker.RootPath) + " --tx " + tx
	if code != exitcode.ExitActionRequired || !strings.Contains(string(advice), want) {
		t.Fatalf("exit %d, advice %s, want %s", code, advice, want)
	}
}

func TestSourceStatusAndUnconfirmedAbort(t *testing.T) {
	src := beginTestSource(t)
	root, tx := src.slot.Root, src.hello.Tx
	invoke := func(args ...string) (int, []byte) {
		t.Helper()
		out, err := os.CreateTemp(t.TempDir(), "result")
		mustOK(t, err)
		stdout := os.Stdout
		os.Stdout = out
		defer func() { os.Stdout = stdout }()
		code := run(append(args, "--json"))
		mustOK(t, out.Close())
		raw, err := os.ReadFile(out.Name())
		mustOK(t, err)
		return code, raw
	}
	before := tree(t, filepath.Dir(root))
	code, raw := invoke("status", "--root", root, "--tx", tx)
	var got struct {
		zaptx.View
		ReadOnly bool `json:"read_only"`
		CanAbort bool `json:"can_abort"`
	}
	mustOK(t, json.Unmarshal(raw, &got))
	if code != 0 || !got.ReadOnly || got.Next != "hello" || got.Tx != tx || got.Phase != "begin" || got.Role != "source" || got.Epoch != 1 || got.Gate != "open" || !got.CanAbort {
		t.Fatalf("status exit %d, output %s", code, raw)
	}
	if !reflect.DeepEqual(tree(t, filepath.Dir(root)), before) {
		t.Fatal("status changed the slot")
	}

	// The registered slot has no dial configuration. Abort must keep its
	// decision pending until a peer confirms cleanup.
	code, raw = invoke("abort", "--root", root, tx)
	var refusal struct {
		Exit  int
		Error string
	}
	mustOK(t, json.Unmarshal(raw, &refusal))
	if code != 6 || refusal.Exit != 6 || refusal.Error == "" {
		t.Fatalf("abort exit %d, output %s", code, raw)
	}
	view, err := zaptx.Read(root, tx)
	mustOK(t, err)
	if view.Phase != "aborting" || view.Next != "abort" || view.Gate != "open" {
		t.Fatalf("unconfirmed abort: %+v", view)
	}
}
