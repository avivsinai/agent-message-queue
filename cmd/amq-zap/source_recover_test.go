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
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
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
	return zaptx.HelloOK{}, nil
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

func TestSourceBeginPrecedesHelloAndAbortReconnects(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	slot := destinationSlot(t)
	slot.PeerHostID = "other"
	slot.Incarnation = strings.Repeat("a", 32)
	if err := zapslot.Add(slot); err != nil {
		t.Fatal(err)
	}
	gate, marker, err := zapgate.Status(slot.Root)
	if err != nil {
		t.Fatal(err)
	}
	plan := planReport{Peer: slot.PeerHostID, Source: gate, Destination: planDestination{ProbeOK: zaptx.ProbeOK{DstSlotIncarnation: strings.Repeat("b", 32)}}}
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
	if err := zaptx.Append(slot.Root, src.hello.Tx, zaptx.Record{Phase: "fenced"}); err != nil {
		t.Fatal(err)
	}
	gate, marker, err = zapgate.Status(slot.Root)
	if err != nil {
		t.Fatal(err)
	}
	if err := zaptx.FenceSource(marker, src.hello.Tx, gate); err != nil {
		t.Fatal(err)
	}
	peer := &sourceRecoveryPeer{drop: "abort"}
	dial := func(_ context.Context, _, _ string, run func(context.Context, zaptx.Peer) error) error {
		return run(context.Background(), peer)
	}
	if err := abortSourceDial(context.Background(), slot.Root, src.hello.Tx, dial); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("unconfirmed abort: %v", err)
	}
	gate, _, err = zapgate.Status(slot.Root)
	if err != nil {
		t.Fatal(err)
	}
	if gate.State != zapgate.StateClosed || gate.Reason != zapgate.ReasonTransferFence {
		t.Fatalf("unconfirmed abort reopened admission: %+v", gate)
	}
	peer.drop = ""
	if err := abortSourceDial(context.Background(), slot.Root, src.hello.Tx, dial); err != nil {
		t.Fatal(err)
	}
	if peer.aborts != 2 || peer.helloTx != src.hello.Tx {
		t.Fatalf("abort reconnect: aborts=%d hello=%q", peer.aborts, peer.helloTx)
	}
	gate, _, err = zapgate.Status(slot.Root)
	if err != nil {
		t.Fatal(err)
	}
	if gate.State != zapgate.StateOpen {
		t.Fatalf("confirmed abort did not reopen: %+v", gate)
	}
}

func TestSourceRecoveryReplaysRecordedGrant(t *testing.T) {
	for _, phase := range []string{"granted", "activated", "acked"} {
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
			if phase == "acked" {
				if err := zaptx.Append(root, tx, zaptx.Record{Phase: "acked"}); err != nil {
					t.Fatal(err)
				}
			}
			e, err = zaptx.ReadSourceEvidence(root, tx)
			if err != nil {
				t.Fatal(err)
			}
			drop := phase
			if phase == "granted" {
				drop = "grant"
			}
			peer := &sourceRecoveryPeer{drop: drop}
			if phase == "activated" {
				sourceCrashPoint = func(point string) error {
					if point == "activated" {
						return io.ErrUnexpectedEOF
					}
					return nil
				}
				defer func() { sourceCrashPoint = nil }()
			}
			err = resumeGrantedSource(context.Background(), peer, root, e)
			if phase == "acked" {
				if err != nil {
					t.Fatalf("replay ack: %v", err)
				}
			} else if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("dropped reply: %v", err)
			}
			if phase == "acked" {
				// An ack reply is never authoritative without a durable peer grant,
				// so the recovery entry point would reauthorize before reaching here.
				// This lower-level check proves local replay remains idempotent.
				if err := zaptx.FinishSource(root, tx); err != nil {
					t.Fatal(err)
				}
				peer.drop = ""
				if err := resumeGrantedSource(context.Background(), peer, root, e); err != nil {
					t.Fatal(err)
				}
			}
			e, err = zaptx.ReadSourceEvidence(root, tx)
			if err != nil {
				t.Fatal(err)
			}
			peer.drop = ""
			sourceCrashPoint = nil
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
