//go:build darwin || linux

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

func reclaimJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	mustOK(t, err)
	return raw
}

func grantedSlot(t *testing.T, ack bool, seed func(string)) (zapslot.Slot, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	dir, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	root, workspace, control := filepath.Join(dir, "queue"), filepath.Join(dir, "workspace"), filepath.Join(dir, "control")
	mustOK(t, fsq.EnsureRootDirs(root))
	if seed != nil {
		seed(root)
	}
	mustOK(t, os.Mkdir(workspace, 0700))
	if code := run([]string{"slot", "add", "demo", "--root", root, "--workspace", workspace, "--control", control, "--peer", "hostb", "--json"}); code != 0 {
		t.Fatalf("slot add: exit %d", code)
	}
	before, err := zapslot.Load("demo")
	mustOK(t, err)
	return before, recordGrant(t, before, ack)
}

func recordGrant(t *testing.T, before zapslot.Slot, ack bool) string {
	t.Helper()
	root := before.Root
	tx := strings.Repeat("1", 32)
	h := zaptx.Hello{Proto: 1, Tx: tx, Env: before.Env, SrcSlot: before.Incarnation, DstSlot: strings.Repeat("2", 32), Role: zaptx.Destination,
		Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("3", 32)}
	mustOK(t, zaptx.Start(root, before.PeerHostID, h, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		return zaptx.Slot{Env: h.Env, Local: h.SrcSlot, Remote: h.DstSlot, Role: zaptx.Source, Peer: before.PeerHostID}, zaptx.History{GrantHash: h.Predecessor}, nil
	}))
	mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "fenced"}))
	g, m, err := zapgate.Status(root)
	mustOK(t, err)
	mustOK(t, zaptx.FenceSource(m, tx, g))
	src, err := zaptx.ReadSourceEvidence(root, tx)
	mustOK(t, err)
	p := zaptx.Prepared{Tx: tx, Digest: strings.Repeat("f", 64), Nonce: strings.Repeat("4", 32)}
	mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "sealed", Digest: p.Digest}))
	mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "prepared", Digest: p.Digest, Nonce: p.Nonce}))
	mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "granted", GrantHash: zaptx.GrantDigest(tx, src.Begin, p)}))
	reason := zapgate.ReasonTransferFence
	if ack {
		mustOK(t, zaptx.CompleteSourceAck(root, tx))
		reason = zapgate.ReasonSurrendered
	}
	g, _, err = zapgate.Status(root)
	mustOK(t, err)
	if g.State != zapgate.StateClosed || g.Reason != reason {
		t.Fatalf("source gate: %+v", g)
	}
	return tx
}

func confirmedReclaim(t *testing.T, s zapslot.Slot, tx string) string {
	t.Helper()
	e, err := zapslot.InspectRecovery(s.Root, s.Env, "")
	mustOK(t, err)
	if e.Tx != tx || e.Reclaimed || e.Remote != strings.Repeat("2", 32) || e.Epoch != 1 || e.RetirementText() != "retired "+s.PeerHostID+" "+e.Remote+" epoch 1 checkpoint "+tx {
		t.Fatalf("reclaim evidence: %+v", e)
	}
	var out strings.Builder
	in := strings.NewReader(e.LossText() + "\n" + e.RetirementText() + "\n")
	if code := runConfirmedRecovery([]string{"reclaim", "--root", s.Root, s.Env}, in, &out); code != 0 {
		t.Fatalf("reclaim: exit %d: %s", code, out.String())
	}
	return out.String()
}

func assertAttestation(t *testing.T, journal []byte, tx, newEnv, retirement string) {
	t.Helper()
	journal = bytes.TrimSpace(journal)
	var record zaptx.Record
	mustOK(t, json.Unmarshal(journal[bytes.LastIndexByte(journal, '\n')+1:], &record))
	a := record.Reclaimed
	if record.Phase != "superseded" || record.Reason != "reclaim" || a == nil || a.Checkpoint != tx || a.Epoch != 1 || a.NewEnv != newEnv || a.Loss != "lose work after "+tx+" epoch 1" || a.Retirement != retirement {
		t.Fatalf("recovery attestation: %+v", a)
	}
}

func TestReclaimAttestsReplaysAndRetiresLateRecovery(t *testing.T) {
	before, tx := grantedSlot(t, true, nil)
	root, control := before.Root, before.Control
	retiredGate, _, err := zapgate.Status(root)
	mustOK(t, err)
	args := []string{"reclaim", "--root", root, before.Env}
	t.Run("reject piped confirmations", func(t *testing.T) {
		e, err := zapslot.InspectRecovery(root, before.Env, "")
		mustOK(t, err)
		r, w, err := os.Pipe()
		mustOK(t, err)
		defer func() { _ = r.Close() }()
		_, err = w.WriteString(e.LossText() + "\n" + e.RetirementText() + "\n")
		mustOK(t, w.Close())
		mustOK(t, err)
		stdin := os.Stdin
		defer func() { os.Stdin = stdin }()
		os.Stdin = r
		if code := run(args); code != 6 {
			t.Fatalf("non-terminal reclaim: exit %d", code)
		}
	})
	printed := confirmedReclaim(t, before, tx)
	for _, want := range []string{"Last transaction: " + tx, "Peer host: hostb", "Work done on hostb after ", " is lost.", "Stop every seat on hostb and any copy that can restart them.", "gate closed/recovery"} {
		if !strings.Contains(printed, want) {
			t.Fatalf("confirmation output %q lacks %q", printed, want)
		}
	}
	after, err := zapslot.Load("demo")
	mustOK(t, err)
	successor := after.Incarnation
	if after.Incarnation == before.Incarnation || after.Root != before.Root || after.Workspace != before.Workspace || !after.Created.Equal(before.Created) {
		t.Fatalf("reclaimed slot: before %+v after %+v", before, after)
	}
	g, m, err := zapgate.Status(root)
	mustOK(t, err)
	if g.State != zapgate.StateClosed || g.Reason != zapgate.ReasonRecovery || g.Incarnation != after.Incarnation || m.Incarnation != after.Incarnation {
		t.Fatalf("recovery gate: %+v marker %+v", g, m)
	}
	if _, err := zaptx.Read(root, tx); !errors.Is(err, zaptx.ErrSuperseded) {
		t.Fatalf("late read: %v", err)
	}
	if err := zaptx.FinishSource(root, tx); !errors.Is(err, zaptx.ErrSuperseded) {
		t.Fatalf("late recovery: %v", err)
	}
	lateHello := zaptx.Hello{Proto: 1, Tx: tx, Env: "demo", SrcSlot: before.Incarnation, DstSlot: strings.Repeat("2", 32), Role: zaptx.Destination, Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("3", 32)}
	if err := zaptx.AuthorizeHello(root, "hostb", lateHello, zaptx.Slot{Env: "demo", Local: before.Incarnation, Remote: strings.Repeat("2", 32), Peer: "hostb", Role: zaptx.Source}); !errors.Is(err, zaptx.ErrSuperseded) {
		t.Fatalf("late hello: %v", err)
	}
	if _, err := zaptx.NextHistory(root); err != nil {
		t.Fatalf("new incarnation history: %v", err)
	}
	replay := func(t *testing.T) {
		t.Helper()
		if code := runConfirmedRecovery(args, strings.NewReader(""), io.Discard); code != 0 {
			t.Fatalf("CLI replay exit %d", code)
		}
		got, err := zapslot.Load("demo")
		mustOK(t, err)
		if got.Incarnation != successor {
			t.Fatalf("replay incarnation = %s, want %s", got.Incarnation, successor)
		}
	}
	replay(t)
	// Rewind only the files whose writes have separate durable commit points.
	// Each replay must resume the same attested incarnation.
	oldSlot := reclaimJSON(t, before)
	oldMarker := reclaimJSON(t, zapgate.Marker{Env: before.Env, Incarnation: before.Incarnation, Control: control, RootPath: root, RootToken: before.RootIdentity})
	oldGate := reclaimJSON(t, retiredGate)
	for _, step := range []string{"slot", "marker", "marker-only"} {
		t.Run("replay after "+step, func(t *testing.T) {
			mustOK(t, os.WriteFile(filepath.Join(control, zapslot.SlotFilename), oldSlot, 0600))
			mustOK(t, os.WriteFile(zapgate.BindingPath(root), oldMarker, 0600))
			mustOK(t, os.WriteFile(filepath.Join(control, zapgate.GateName), oldGate, 0600))
			if step == "marker" || step == "marker-only" {
				mustOK(t, os.WriteFile(filepath.Join(control, zapslot.SlotFilename), reclaimJSON(t, after), 0600))
			}
			if step == "marker-only" {
				mustOK(t, os.WriteFile(zapgate.BindingPath(root), reclaimJSON(t, m), 0600))
			}
			replay(t)
		})
	}
	journal, err := os.ReadFile(filepath.Join(control, "tx", tx+".jsonl"))
	mustOK(t, err)
	if strings.Count(string(journal), `"phase":"superseded"`) != 1 {
		t.Fatalf("superseding journal: %s", journal)
	}
	assertAttestation(t, journal, tx, "", "retired hostb "+strings.Repeat("2", 32)+" epoch 1 checkpoint "+tx)
}

// Review found that checking the superseded transaction ID alone misses a
// retired peer that returns with a fresh transaction after a lost acknowledgement.
func TestReclaimRefusesRetiredPeerOnNewTransaction(t *testing.T) {
	s, tx := grantedSlot(t, false, nil)
	retired, err := zaptx.ReadSourceEvidence(s.Root, tx)
	mustOK(t, err)
	confirmedReclaim(t, s, tx)
	after, err := zapslot.Load(s.Env)
	mustOK(t, err)
	h := zaptx.Hello{Proto: 1, Tx: strings.Repeat("c", 32), Env: s.Env, SrcSlot: retired.Begin.DstSlot, DstSlot: after.Incarnation, Role: zaptx.Source,
		Epoch: retired.Grant.Epoch + 1, Predecessor: retired.Grant.GrantHash, Nonce: strings.Repeat("d", 32)}
	slot := zaptx.Slot{Env: s.Env, Local: after.Incarnation, Remote: h.SrcSlot, Peer: "hostb", Role: zaptx.Destination}
	dir := filepath.Dir(s.Root)
	before := tree(t, dir)
	if err := zaptx.AuthorizeHello(s.Root, "hostb", h, slot); !errors.Is(err, zaptx.ErrSuperseded) {
		t.Fatalf("retired peer hello: %v", err)
	}
	if !maps.Equal(before, tree(t, dir)) {
		t.Fatal("late hello changed local state")
	}
}

func TestForkWithoutPeerRetirement(t *testing.T) {
	s, tx := grantedSlot(t, true, nil)
	e, err := zapslot.InspectRecovery(s.Root, s.Env, "")
	mustOK(t, err)
	dir := filepath.Dir(s.Root)
	before := tree(t, dir)
	var out strings.Builder
	args := []string{"reclaim", "--root", s.Root, s.Env}
	if code := runConfirmedRecovery(args, strings.NewReader(e.LossText()+"\n"), &out); code != 6 || !strings.Contains(out.String(), "amq-zap fork --root ") || !strings.Contains(out.String(), "demo --as NEWENV") {
		t.Fatalf("missing retirement: exit %d: %s", code, out.String())
	}
	if !maps.Equal(before, tree(t, dir)) {
		t.Fatal("reclaim changed local state without retirement")
	}
	args = []string{"fork", "--root", s.Root, s.Env, "--as", "copy"}
	if code := runConfirmedRecovery(args, strings.NewReader(e.LossText()+"\n"), &out); code != 0 {
		t.Fatalf("fork: exit %d: %s", code, out.String())
	}
	if _, err := zapslot.Load(s.Env); !errors.Is(err, zaptx.ErrSuperseded) {
		t.Fatalf("old registration: %v", err)
	}
	fork, err := zapslot.Load("copy")
	mustOK(t, err)
	g, _, err := zapgate.Status(s.Root)
	mustOK(t, err)
	if fork.Env != "copy" || fork.Incarnation == s.Incarnation || g.Incarnation != fork.Incarnation || g.State != zapgate.StateClosed || g.Reason != zapgate.ReasonRecovery {
		t.Fatalf("fork: %+v gate: %+v", fork, g)
	}
	// Review found the pull handler rejected a retired environment as unknown after a fork.
	cfg := destinationConfig(newDestination(t.Context(), fork))
	configurePullSource(t.Context(), &cfg, fork)
	_, err = cfg.AuthorizePull(s.PeerHostID, zaptx.Pull{Proto: 1, Env: s.Env, DstSlot: e.Remote, Epoch: e.Epoch, Versions: cfg.Versions})
	if !errors.Is(err, zaptx.ErrSuperseded) {
		t.Fatalf("retired environment pull: %v", err)
	}
	h, err := zaptx.NextHistory(s.Root)
	mustOK(t, err)
	if h.Epoch != 0 || h.GrantHash != strings.Repeat("0", 64) {
		t.Fatalf("fork inherited grant history: %+v", h)
	}
	journal := filepath.Join(s.Control, "tx", tx+".jsonl")
	raw, err := os.ReadFile(journal)
	mustOK(t, err)
	if before[journal] == "" || !strings.HasPrefix(string(raw), before[journal]) {
		t.Fatal("fork lost original transfer records")
	}
	assertAttestation(t, raw, tx, "copy", "")
}
