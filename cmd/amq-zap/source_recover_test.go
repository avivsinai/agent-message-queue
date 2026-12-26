//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
	"github.com/creack/pty"
)

type sourceRecoveryPeer struct {
	zaptx.Peer
	drop    string
	grants  []zaptx.Grant
	aborts  int
	helloTx string
}

func (p *sourceRecoveryPeer) Grant(_ context.Context, grant zaptx.Grant) error {
	p.grants = append(p.grants, grant)
	if p.drop == "grant" {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (p *sourceRecoveryPeer) Activated(_ context.Context) (zaptx.Activated, error) {
	if p.drop == "activated" {
		return zaptx.Activated{}, io.ErrUnexpectedEOF
	}
	grant := p.grants[len(p.grants)-1]
	return zaptx.Activated{Tx: grant.Tx, Epoch: grant.Epoch}, nil
}

func (p *sourceRecoveryPeer) Hello(_ context.Context, h zaptx.Hello) (zaptx.HelloOK, error) {
	p.helloTx = h.Tx
	return zaptx.HelloOK{Versions: h.Versions}, nil
}

func (p *sourceRecoveryPeer) Abort(_ context.Context, _ string) error {
	p.aborts++
	if p.drop == "abort" {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (p *sourceRecoveryPeer) Ack(_ context.Context, _ string) error {
	if p.drop == "ack" {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func sourcePlan(t *testing.T) (zapslot.Slot, planReport) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	slot := destinationSlot(t)
	slot.PeerHostID = "other"
	slot.Incarnation = strings.Repeat("a", 32)
	if err := zapslot.Add(slot); err != nil {
		t.Fatal(err)
	}
	gate, _, err := zapgate.Status(slot.Root)
	if err != nil {
		t.Fatal(err)
	}
	plan := planReport{Peer: slot.PeerHostID, Source: gate, Destination: planDestination{ProbeOK: zaptx.ProbeOK{DstSlotIncarnation: strings.Repeat("b", 32)}}}
	return slot, plan
}

// Review found a probe-only receiver could leave the source fenced.
func TestPushRefusesUnwiredPeerBeforeBegin(t *testing.T) {
	slot, plan := sourcePlan(t)
	err := plan.settlePush(slot)
	var refusal *zapwire.Refusal
	if !errors.As(err, &refusal) || refusal.Code != "NOT_SUPPORTED" || !strings.Contains(refusal.Line, slot.PeerHostID) || !strings.Contains(refusal.Line, "zap_push") {
		t.Fatalf("probe-only peer: %v", err)
	}
	if g, _, err := zapgate.Status(slot.Root); err != nil || g != plan.Source {
		t.Fatalf("changed gate %+v: %v", g, err)
	}
	if _, err := zaptx.NextHistory(slot.Root); err != nil {
		t.Fatal(err)
	}
}

func beginTestSource(t *testing.T) preparedSource {
	t.Helper()
	slot, plan := sourcePlan(t)
	plan.Destination.Versions = map[string]string{"zap_push": "1"}
	src, err := prepareSource(slot, plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := src.begin(); err != nil {
		t.Fatal(err)
	}
	e, err := zaptx.ReadSourceEvidence(slot.Root, src.hello.Tx)
	if err != nil {
		t.Fatal(err)
	}
	if e.View.Phase != "begin" || e.View.Next != "hello" {
		t.Fatalf("write-ahead begin: %+v", e.View)
	}
	return src
}

// Review found a lost abort reply freed the transfer too early, and a
// pause/resume then stranded an unconfirmed abort in the open generation.
func TestSourceAbortReconnects(t *testing.T) {
	for _, when := range []string{"before fence", "after fence"} {
		t.Run(when, func(t *testing.T) {
			src := beginTestSource(t)
			root, tx := src.slot.Root, src.hello.Tx
			seal := filepath.Join(src.slot.Control, "seal-"+tx)
			if when == "after fence" {
				mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "fenced"}))
				mustOK(t, zaptx.FenceSource(src.marker, tx, src.plan.Source))
				put(t, filepath.Join(seal, "root"), []byte("sealed"))
			} else if code, text := runPrinted(t, "status", "--root", root); code != 0 || !strings.Contains(text, "run amq-zap abort --root "+hookfile.ShellQuote(src.marker.RootPath)+" "+tx+"\n") {
				// Review of agent-message-queue-e4g4: status named recover, which
				// always refuses a push that the other computer did not answer.
				t.Fatalf("status before the peer answered: exit %d, %s", code, text)
			}
			peer := &sourceRecoveryPeer{drop: "abort"}
			dial := func(ctx context.Context, _, _ string, run func(context.Context, zaptx.Peer) error) error {
				return run(ctx, peer)
			}
			if err := abortSourceDial(t.Context(), root, tx, dial); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("unconfirmed abort: %v", err)
			}
			if _, err := zaptx.NextHistory(root); !errors.Is(err, zaptx.ErrBusy) {
				t.Fatalf("unconfirmed cleanup allowed new transfer: %v", err)
			}
			if when == "before fence" {
				mustOK(t, zapgate.Pause(root))
				mustOK(t, zapgate.Resume(root))
			} else {
				gate, _, err := zapgate.Status(root)
				mustOK(t, err)
				if gate.State != zapgate.StateClosed || gate.Reason != zapgate.ReasonTransferFence {
					t.Fatalf("unconfirmed abort reopened admission: %+v", gate)
				}
			}
			v, err := zaptx.Read(root, tx)
			if err != nil || v.Next != "abort" {
				t.Fatalf("missing abort recovery: %+v %v", v, err)
			}
			peer.drop = ""
			mustOK(t, abortSourceDial(t.Context(), root, tx, dial))
			if peer.aborts != 2 || peer.helloTx != tx {
				t.Fatalf("abort reconnect: aborts=%d hello=%q", peer.aborts, peer.helloTx)
			}
			gate, _, err := zapgate.Status(root)
			mustOK(t, err)
			if gate.State != zapgate.StateOpen {
				t.Fatalf("confirmed abort did not reopen: %+v", gate)
			}
			_, err = zaptx.NextHistory(root)
			mustOK(t, err)
			if _, err := os.Stat(seal); !os.IsNotExist(err) {
				t.Fatalf("aborted seal still present: %v", err)
			}
		})
	}
}

func TestSourceRecoveryReplaysRecordedGrant(t *testing.T) {
	for _, phase := range []string{"grant", "activated"} {
		t.Run(phase, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "root")
			control := filepath.Join(t.TempDir(), "control")
			if err := fsq.EnsureRootDirs(root); err != nil {
				t.Fatal(err)
			}
			tx := strings.Repeat("1", 32)
			begin := zaptx.Begin{Env: "demo", Role: zaptx.Source, SrcSlot: strings.Repeat("a", 32), DstSlot: strings.Repeat("b", 32), Peer: "other", Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
			if err := zapgate.SlotAdd(root, control, begin.Env, begin.SrcSlot); err != nil {
				t.Fatal(err)
			}
			g, marker, err := zapgate.Status(root)
			if err != nil {
				t.Fatal(err)
			}
			h := zaptx.Hello{Proto: 1, Tx: tx, Env: begin.Env, Role: zaptx.Destination, SrcSlot: begin.SrcSlot, DstSlot: begin.DstSlot, Epoch: 1, Predecessor: begin.Predecessor, Nonce: begin.Nonce}
			authority := func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
				return zaptx.Slot{Env: begin.Env, Local: begin.SrcSlot, Remote: begin.DstSlot, Peer: begin.Peer, Role: zaptx.Source}, zaptx.History{GrantHash: begin.Predecessor}, nil
			}
			if err := zaptx.Start(root, begin.Peer, h, authority); err != nil {
				t.Fatal(err)
			}
			for _, record := range []zaptx.Record{{Phase: "fenced"}, {Phase: "sealed", Digest: strings.Repeat("d", 64)}, {Phase: "prepared", Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32)}} {
				if err := zaptx.Append(root, tx, record); err != nil {
					t.Fatal(err)
				}
				if record.Phase == "fenced" {
					if err := zaptx.FenceSource(marker, tx, g); err != nil {
						t.Fatal(err)
					}
				}
			}
			e, err := zaptx.ReadSourceEvidence(root, tx)
			if err != nil {
				t.Fatal(err)
			}
			if err := zaptx.Append(root, tx, zaptx.Record{Phase: "granted", GrantHash: e.Grant.GrantHash}); err != nil {
				t.Fatal(err)
			}
			e, err = zaptx.ReadSourceEvidence(root, tx)
			if err != nil {
				t.Fatal(err)
			}
			// A local settlement must never retire durable grant evidence.
			if phase == "grant" {
				if _, err := zaptx.InspectLocalAbort(root, tx); !errors.Is(err, zaptx.ErrConflict) {
					t.Fatalf("granted transaction eligible for local settlement: %v", err)
				}
			}
			peer := &sourceRecoveryPeer{drop: phase}
			if err := resumeGrantedSource(context.Background(), peer, root, e); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("dropped reply: %v", err)
			}
			e, err = zaptx.ReadSourceEvidence(root, tx)
			if err != nil {
				t.Fatal(err)
			}
			peer.drop = ""
			if err := resumeGrantedSource(context.Background(), peer, root, e); err != nil {
				t.Fatal(err)
			}
			if len(peer.grants) < 2 {
				t.Fatalf("missing grant replay: %+v", peer.grants)
			}
			for _, grant := range peer.grants[1:] {
				if grant != peer.grants[0] {
					t.Fatalf("grant changed across replay: %+v", peer.grants)
				}
			}
			view, err := zaptx.Read(root, tx)
			if err != nil {
				t.Fatal(err)
			}
			if view.Phase != "acked" || view.Next != "none" {
				t.Fatalf("terminal view: %+v", view)
			}
			gate, _, err := zapgate.Status(root)
			if err != nil {
				t.Fatal(err)
			}
			if gate.State != zapgate.StateClosed || gate.Reason != zapgate.ReasonSurrendered {
				t.Fatalf("source admission: %+v", gate)
			}
			journal, err := os.ReadFile(filepath.Join(control, "tx", tx+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if got := bytes.Count(journal, []byte(`"phase":"acked"`)); got != 1 {
				t.Fatalf("acked records %d, journal %s", got, journal)
			}
		})
	}
}

// Review of agent-message-queue-e4g4: after a push stopped and the user paused
// the queue, status named a command that the pause refuses.
func TestStoppedPushOnPausedQueueNamesResumeFirst(t *testing.T) {
	for _, phase := range []string{"begin", "fenced"} {
		t.Run(phase, func(t *testing.T) {
			src := beginTestSource(t)
			root, tx := src.slot.Root, src.hello.Tx
			if phase == "fenced" {
				mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "fenced"}))
			}
			mustOK(t, zapgate.Pause(root))
			dir := hookfile.ShellQuote(src.marker.RootPath)
			want := "amq-zap resume --root " + dir + " && amq-zap abort --root " + dir + " " + tx
			if code, text := runPrinted(t, "status", "--root", root); code != 0 || !strings.HasSuffix(text, " run "+want+"\n") {
				t.Fatalf("status exit %d, %s", code, text)
			}
			mustOK(t, zapgate.Resume(root))
			want = "amq-zap abort --root " + dir + " " + tx
			if code, text := runPrinted(t, "status", "--root", root); code != 0 || !strings.HasSuffix(text, " run "+want+"\n") {
				t.Fatalf("status after the resume: exit %d, %s", code, text)
			}
			mustOK(t, abortSourceDial(t.Context(), root, tx, func(ctx context.Context, _, _ string, run func(context.Context, zaptx.Peer) error) error {
				return run(ctx, &sourceRecoveryPeer{})
			}))
		})
	}
	t.Run("other computer", func(t *testing.T) {
		src := beginTestSource(t)
		view := zaptx.View{Pull: true, Role: zaptx.Source, Phase: "begin", Tx: src.hello.Tx}
		text := findOpenTransfer(src.marker, zapgate.Gate{State: zapgate.StateClosed, Reason: zapgate.ReasonManualPause}, view).String()
		want := " run amq-zap resume --root " + hookfile.ShellQuote(src.marker.RootPath) + " here. Then run this on other: amq-zap recover --slot " + src.slot.Env + " " + view.Tx
		if !strings.HasSuffix(text, want) {
			t.Fatalf("status of the paused source of a pull: %s", text)
		}
	})
	// Review of agent-message-queue-1frk: after a pause of the other computer
	// before its fence, also when that pause had ended, no command ended the push.
	t.Run("other computer before its fence", func(t *testing.T) {
		ctx, home := t.Context(), t.TempDir()
		t.Setenv("HOME", home)
		dst := destinationSlot(t)
		dst.PeerHostID = "source"
		mustOK(t, zapslot.Add(dst))
		t.Setenv("HOME", t.TempDir())
		src := resumeFixture(t, dst, "sealed")
		dial := func(ctx context.Context, _, _ string, run func(context.Context, zaptx.Peer) error) error {
			d := newDestination(ctx, dst)
			d.withPreparer(&fakePreparer{control: dst.Control})
			defer func() { _ = d.Close() }()
			return run(ctx, resumePeer{t: t, home: home, d: d})
		}
		writer, err := zapgate.AcquireWriterLease(dst.Root)
		mustOK(t, err)
		if err := dial(ctx, "", "", func(ctx context.Context, p zaptx.Peer) error {
			_, err := p.Hello(ctx, src.hello)
			return err
		}); err == nil {
			t.Fatal("the fence closed during a write")
		}
		writer.Release()
		mustOK(t, zapgate.Pause(dst.Root))

		resume := " run amq-zap resume --root " + hookfile.ShellQuote(dst.Root)
		view := zaptx.View{Role: zaptx.Destination, Phase: "begin", Tx: src.hello.Tx}
		gate, marker, err := zapgate.Status(dst.Root)
		mustOK(t, err)
		if text := findOpenTransfer(marker, gate, view).String(); !strings.Contains(text, resume+" here. Then the status") {
			t.Fatalf("status of the paused destination: %s", text)
		}
		if err := abortSourceDial(ctx, src.slot.Root, src.hello.Tx, dial); err == nil || !strings.Contains(err.Error(), "run this there: amq-zap resume --root ") {
			t.Fatalf("abort during the pause: %v", err)
		}
		mustOK(t, zapgate.Resume(dst.Root))
		if v, err := zaptx.Read(dst.Root, src.hello.Tx); err != nil || v.Next != "fence" {
			t.Fatalf("destination after the pause %+v: %v", v, err)
		}
		mustOK(t, abortSourceDial(ctx, src.slot.Root, src.hello.Tx, dial))
		if v, err := zaptx.Read(dst.Root, src.hello.Tx); err != nil || v.Phase != "aborted" || v.Next != "none" || v.Gate != zapgate.StateOpen {
			t.Fatalf("destination after the abort %+v: %v", v, err)
		}
	})
}

// With an unreachable peer, only the owner can release an unconfirmed abort.
func TestOwnerSettlesPendingSourceAbort(t *testing.T) {
	for _, phase := range []string{"begin", "closing", "sealed"} {
		t.Run(phase, func(t *testing.T) {
			src := beginTestSource(t)
			root, tx := src.slot.Root, src.hello.Tx
			wantGate := src.plan.Source
			// Review found local settlement stranded a sealed source after peer loss.
			if phase == "sealed" {
				mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "fenced"}))
				mustOK(t, zaptx.FenceSource(src.marker, tx, src.plan.Source))
				mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "sealed", Digest: strings.Repeat("d", 64)}))
				wantGate.Generation += 2 // Close and reopen.
			}
			// Review of agent-message-queue-e4g4: a push that ended while it waited
			// for a running command stayed closed without its peer.
			var running *zapgate.Handle
			if phase == "closing" {
				var err error
				running, err = zapgate.Admit(root)
				mustOK(t, err)
				defer running.Release()
				mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "fenced"}))
				gate := src.plan.Source
				gate.State, gate.Reason, gate.Generation = zapgate.StateClosing, zapgate.ReasonTransferFence, gate.Generation+1
				mustOK(t, zapgate.WriteGate(src.slot.Control, gate))
				wantGate.Generation += 2
			}
			peer := &sourceRecoveryPeer{drop: "abort"}
			err := abortSourceDial(t.Context(), root, tx, func(ctx context.Context, _, _ string, run func(context.Context, zaptx.Peer) error) error {
				return run(ctx, peer)
			})
			if !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), tx+" --settle-local") {
				t.Fatalf("missing settlement remedy: %v", err)
			}
			if _, err := zaptx.NextHistory(root); !errors.Is(err, zaptx.ErrBusy) {
				t.Fatalf("missing peer did not block transfer: %v", err)
			}
			master, slave, err := pty.Open()
			mustOK(t, err)
			defer func() { _ = master.Close(); _ = slave.Close() }()
			in, out := os.Stdin, os.Stdout
			defer func() { os.Stdin, os.Stdout = in, out }()
			os.Stdin, os.Stdout = slave, slave
			if running != nil {
				evidence, err := zaptx.InspectLocalAbort(root, tx)
				mustOK(t, err)
				if err := zaptx.SettleLocalAbort(root, evidence); err == nil || !strings.HasPrefix(err.Error(), "WRITERS_ACTIVE: ") {
					t.Fatalf("settled while a command still ran: %v", err)
				}
				running.Release()
			}
			_, err = master.WriteString("settle-local " + tx + "\n")
			mustOK(t, err)
			if code := run([]string{"abort", "--root", root, tx, "--settle-local"}); code != 0 {
				t.Fatalf("local settlement exit %d", code)
			}
			history, err := zaptx.NextHistory(root)
			mustOK(t, err)
			gate, _, err := zapgate.Status(root)
			mustOK(t, err)
			view, err := zaptx.Read(root, tx)
			mustOK(t, err)
			if history.Epoch != 0 || gate != wantGate || view.Phase != "aborted" || view.Next != "none" || peer.aborts != 1 {
				t.Fatalf("history %+v gate %+v transfer %+v requests %d", history, gate, view, peer.aborts)
			}
		})
	}
}
