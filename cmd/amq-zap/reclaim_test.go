//go:build darwin || linux

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/creack/pty"
)

func reclaimJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	mustOK(t, err)
	return raw
}

func TestReclaimAttestsReplaysAndRetiresLateRecovery(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	root, workspace, control := filepath.Join(dir, "queue"), filepath.Join(dir, "workspace"), filepath.Join(dir, "control")
	mustOK(t, fsq.EnsureRootDirs(root))
	mustOK(t, os.Mkdir(workspace, 0700))
	if code := run([]string{"slot", "add", "demo", "--root", root, "--workspace", workspace, "--control", control, "--peer", "hostb", "--json"}); code != 0 {
		t.Fatalf("slot add: exit %d", code)
	}
	before, err := zapslot.Load("demo")
	mustOK(t, err)
	tx := strings.Repeat("1", 32)
	h := zaptx.Hello{Proto: 1, Tx: tx, Env: "demo", SrcSlot: before.Incarnation, DstSlot: strings.Repeat("2", 32), Role: zaptx.Destination,
		Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("3", 32)}
	mustOK(t, zaptx.Start(root, "hostb", h, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		return zaptx.Slot{Env: h.Env, Local: h.SrcSlot, Remote: h.DstSlot, Role: zaptx.Source, Peer: "hostb"}, zaptx.History{GrantHash: h.Predecessor}, nil
	}))
	mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "fenced"}))
	g, m, err := zapgate.Status(root)
	mustOK(t, err)
	mustOK(t, zaptx.FenceSource(m, tx, g))
	retiredGate, _, err := zapgate.Status(root)
	mustOK(t, err)
	g = retiredGate
	if g.State != zapgate.StateClosed || g.Reason != zapgate.ReasonTransferFence {
		t.Fatalf("source gate: %+v", g)
	}
	if code := run([]string{"reclaim", "demo"}); code != 6 {
		t.Fatalf("non-terminal reclaim: exit %d", code)
	}
	master, slave, err := pty.Open()
	mustOK(t, err)
	stdin, stdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = slave, slave
	output := make(chan string, 1)
	go func() {
		var transcript []byte
		buf := make([]byte, 4096)
		for {
			n, readErr := master.Read(buf)
			transcript = append(transcript, buf[:n]...)
			if readErr != nil || strings.Contains(string(transcript), "gate closed/recovery") {
				output <- string(transcript)
				return
			}
		}
	}()
	code := make(chan int, 1)
	go func() {
		defer func() { os.Stdin, os.Stdout = stdin, stdout }()
		code <- run([]string{"reclaim", "demo"})
	}()
	_, err = master.WriteString("demo\nretired hostb\n")
	mustOK(t, err)
	if got := <-code; got != 0 {
		t.Fatalf("terminal reclaim: exit %d", got)
	}
	var printed string
	select {
	case printed = <-output:
	case <-time.After(5 * time.Second):
		t.Fatal("terminal output did not complete")
	}
	mustOK(t, slave.Close())
	mustOK(t, master.Close())
	for _, want := range []string{"Last transaction: " + tx, "Peer host: hostb", "Work done on hostb after ", " is lost.", "Stop every seat on hostb and any copy that can restart them."} {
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
	g, m, err = zapgate.Status(root)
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
	replayEvidence, err := zapslot.InspectReclaim("demo")
	mustOK(t, err)
	replayed, err := zapslot.Reclaim("demo", replayEvidence, strings.Repeat("f", 32), time.Now().UTC(), time.Now().UTC())
	mustOK(t, err)
	if replayed.Incarnation != successor {
		t.Fatalf("replay minted %s, want %s", replayed.Incarnation, after.Incarnation)
	}
	// Rewind only the files whose writes have separate durable commit points.
	// Each replay must resume the same attested incarnation.
	oldSlot := reclaimJSON(t, before)
	oldMarker := reclaimJSON(t, zapgate.Marker{Env: before.Env, Incarnation: before.Incarnation, Control: control, RootPath: root, RootToken: before.RootIdentity})
	oldGate := reclaimJSON(t, retiredGate)
	for _, reason := range []string{zapgate.ReasonTransferFence, zapgate.ReasonSurrendered} {
		for _, step := range []string{"slot", "marker", "marker-only"} {
			t.Run("replay after "+step, func(t *testing.T) {
				mustOK(t, os.WriteFile(filepath.Join(control, zapslot.SlotFilename), oldSlot, 0600))
				mustOK(t, os.WriteFile(zapgate.BindingPath(root), oldMarker, 0600))
				var gateFixture []byte = oldGate
				if reason == zapgate.ReasonSurrendered {
					var surrendered zapgate.Gate
					mustOK(t, json.Unmarshal(oldGate, &surrendered))
					surrendered.Reason = reason
					gateFixture = reclaimJSON(t, surrendered)
				}
				mustOK(t, os.WriteFile(filepath.Join(control, zapgate.GateName), gateFixture, 0600))
				if step == "marker" || step == "marker-only" {
					mustOK(t, os.WriteFile(filepath.Join(control, zapslot.SlotFilename), reclaimJSON(t, after), 0600))
				}
				if step == "marker-only" {
					mustOK(t, os.WriteFile(zapgate.BindingPath(root), reclaimJSON(t, m), 0600))
				}
				masterReplay, slaveReplay, ptyErr := pty.Open()
				mustOK(t, ptyErr)
				stdinReplay, stdoutReplay := os.Stdin, os.Stdout
				os.Stdin, os.Stdout = slaveReplay, slaveReplay

				code := run([]string{"reclaim", "demo"})
				os.Stdin, os.Stdout = stdinReplay, stdoutReplay
				mustOK(t, slaveReplay.Close())
				mustOK(t, masterReplay.Close())
				if code != 0 {
					t.Fatalf("CLI replay exit %d", code)
				}
				got, err := zapslot.Load("demo")
				mustOK(t, err)
				if got.Incarnation != successor {
					t.Fatalf("replay incarnation = %s, want %s", got.Incarnation, after.Incarnation)
				}
			})
		}
	}
	journal, err := os.ReadFile(filepath.Join(control, "tx", tx+".jsonl"))
	mustOK(t, err)
	if strings.Count(string(journal), `"phase":"superseded"`) != 1 || !strings.Contains(string(journal), `"reason":"reclaim"`) {
		t.Fatalf("superseding journal: %s", journal)
	}

}

func TestReclaimSupersedesAckedTransfer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, "queue")
	mustOK(t, fsq.EnsureRootDirs(root))
	mustOK(t, os.Mkdir(filepath.Join(home, "work"), 0700))
	if code := run([]string{"slot", "add", "demo", "--root", root, "--workspace", filepath.Join(home, "work"), "--control", filepath.Join(home, "control"), "--peer", "hostb", "--json"}); code != 0 {
		t.Fatalf("slot add %d", code)
	}
	beforeStart, err := zapslot.Load("demo")
	mustOK(t, err)
	b := zaptx.Begin{Env: "demo", Role: zaptx.Source, SrcSlot: beforeStart.Incarnation, DstSlot: strings.Repeat("b", 32), Peer: "hostb", Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("d", 32)}
	tx := strings.Repeat("e", 32)
	mustOK(t, zaptx.Start(root, "hostb", zaptx.Hello{Proto: 1, Tx: tx, Env: b.Env, SrcSlot: b.SrcSlot, DstSlot: b.DstSlot, Role: zaptx.Destination, Epoch: b.Epoch, Predecessor: b.Predecessor, Nonce: b.Nonce}, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		return zaptx.Slot{Env: b.Env, Local: b.SrcSlot, Remote: b.DstSlot, Role: zaptx.Source, Peer: "hostb"}, zaptx.History{GrantHash: b.Predecessor}, nil
	}))
	if err := zaptx.Append(root, tx, zaptx.Record{Phase: "fenced"}); err != nil {
		t.Fatalf("fenced: %v", err)
	}
	mustOK(t, func() error {
		g, m, err := zapgate.Status(root)
		if err != nil {
			return err
		}
		return zaptx.FenceSource(m, tx, g)
	}())
	if err := zaptx.Append(root, tx, zaptx.Record{Phase: "sealed", Digest: strings.Repeat("f", 64)}); err != nil {
		t.Fatalf("sealed: %v", err)
	}
	if err := zaptx.Append(root, tx, zaptx.Record{Phase: "prepared", Digest: strings.Repeat("f", 64), Nonce: strings.Repeat("2", 32)}); err != nil {
		t.Fatalf("prepared: %v", err)
	}
	if err := zaptx.Append(root, tx, zaptx.Record{Phase: "granted", GrantHash: zaptx.GrantDigest(tx, b, zaptx.Prepared{Tx: tx, Digest: strings.Repeat("f", 64), Nonce: strings.Repeat("2", 32)})}); err != nil {
		t.Fatalf("granted: %v", err)
	}
	if err := zaptx.Append(root, tx, zaptx.Record{Phase: "acked"}); err != nil {
		t.Fatalf("acked: %v", err)
	}
	mustOK(t, zaptx.FinishSource(root, tx))
	g, _, err := zapgate.Status(root)
	mustOK(t, err)
	if g.Reason != zapgate.ReasonSurrendered {
		t.Fatalf("gate %+v", g)
	}
	evidence, err := zapslot.InspectReclaim("demo")
	mustOK(t, err)
	if evidence.Tx != tx || evidence.Reclaimed {
		t.Fatalf("evidence %+v", evidence)
	}
	before, err := zapslot.Load("demo")
	mustOK(t, err)
	after, err := zapslot.Reclaim("demo", evidence, strings.Repeat("1", 32), time.Now().UTC(), time.Now().UTC())
	mustOK(t, err)
	if after.Incarnation == before.Incarnation {
		t.Fatal("incarnation did not change")
	}
	if err := zaptx.FinishSource(root, tx); !errors.Is(err, zaptx.ErrSuperseded) {
		t.Fatalf("late finish: %v", err)
	}
}
