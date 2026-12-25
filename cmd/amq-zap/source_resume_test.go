//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// Drive the destination handler with an isolated slot index on each hello.
type resumePeer struct {
	zaptx.Peer
	t    *testing.T
	home string
	d    *destination
}

func (p resumePeer) Hello(_ context.Context, h zaptx.Hello) (zaptx.HelloOK, error) {
	old := os.Getenv("HOME")
	p.t.Setenv("HOME", p.home)
	defer p.t.Setenv("HOME", old)
	return zaptx.HelloOK{Versions: versions()}, p.d.AuthorizeHello("source", h)
}
func (p resumePeer) Offer(_ context.Context, o zaptx.Offer, r io.Reader) error {
	return p.d.Offer(o, r)
}
func (p resumePeer) Prepared(context.Context) (zaptx.Prepared, error) { return p.d.Prepared() }
func (p resumePeer) Grant(_ context.Context, g zaptx.Grant) error     { return p.d.Grant(g) }
func (p resumePeer) Activated(context.Context) (zaptx.Activated, error) {
	return p.d.Activated(zaptx.Activated{Tx: p.d.tx, Epoch: p.d.begin.Epoch})
}
func (p resumePeer) Ack(_ context.Context, tx string) error { return p.d.Ack(tx) }

func resumeFixture(t *testing.T, dst zapslot.Slot, point string) preparedSource {
	if point != "closing" && point != "fenced" && point != "seal-partial" {
		slot, plan := sourcePlan(t)
		plan.Destination.DstSlotIncarnation = dst.Incarnation
		src, err := prepareSource(slot, plan)
		mustOK(t, err)
		mustOK(t, src.begin())
		return src
	}
	t.Helper()
	slot := destinationSlot(t)
	slot.Workspace = filepath.Dir(slot.Root)
	slot.Incarnation = strings.Repeat("a", 32)
	slot.PeerHostID = planPeer(t, slot.Root)
	mustOK(t, fsq.EnsureAgentDirs(slot.Root, "builder"))
	mustOK(t, zapslot.Add(slot))
	dir := slot.Workspace
	put(t, filepath.Join(dir, ".amq", "zap.json"), []byte(`{"version":1,"env":"proj","root":"root","sessions":[],"repositories":[{"id":"app","worktrees":["tree"]}],"seats":["builder"],"tracker":{"kind":"none","remote":""}}`))
	for _, args := range [][]string{{"init", "-q"}, {"add", ".amq/zap.json"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "declare scope"}, {"worktree", "add", "-q", "-b", "linked", "tree"}} {
		if out, err := zapTestGit(append([]string{"-C", dir}, args...)...); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	scope, err := loadPlanScope(t.Context(), dir, slot.Env, slot.Root)
	mustOK(t, err)
	g, _, err := zapgate.Status(slot.Root)
	mustOK(t, err)
	plan := planReport{Source: g, Scope: scope, Peer: slot.PeerHostID, Handoffs: []zapstate.Handoff{{Root: "base", Seat: "builder", Waived: true}}}
	plan.Destination.DstSlotIncarnation = dst.Incarnation
	src, err := prepareSource(slot, plan)
	mustOK(t, err)
	mustOK(t, src.begin())
	return src
}

// The source crash audit found that recover refused the durable pre-grant
// phases. Stop at each real journal boundary and discard both handlers.
// Review of agent-message-queue-e4g4: status named recover for a push that ended
// while it waited for a live command, and recover always refused.
func TestResumeSourceAfterCrash(t *testing.T) {
	for _, point := range []string{"closing", "fenced", "seal-partial", "sealed", "offer-lost", "prepared"} {
		t.Run(point, func(t *testing.T) {
			ctx := t.Context()
			home := t.TempDir()
			t.Setenv("HOME", home)
			dst := destinationSlot(t)
			dst.PeerHostID = "source"
			mustOK(t, zapslot.Add(dst))
			t.Setenv("HOME", t.TempDir())
			src := resumeFixture(t, dst, point)
			tx, root := src.hello.Tx, src.slot.Root
			connect := func() resumePeer {
				d := newDestination(ctx, dst)
				d.withPreparer(&fakePreparer{control: dst.Control})
				t.Cleanup(func() { _ = d.Close() })
				return resumePeer{t: t, home: home, d: d}
			}
			peer := connect()
			stopSourceAt(t, point, src, peer)
			mustOK(t, peer.d.Close())
			if point == "closing" {
				sourceHome := os.Getenv("HOME")
				t.Setenv("HOME", home)
				want := "Transfer " + tx + " is not finished. The status of the project on source names the next step.\n"
				if code, text := runPrinted(t, "status", "--root", dst.Root); code != 0 || !strings.Contains(text, want) {
					t.Fatalf("status before the files arrive: exit %d, %s", code, text)
				}
				t.Setenv("HOME", sourceHome)
			}
			if point == "fenced" {
				// Review of agent-message-queue-1frk: recover named only the wake
				// repair, which refuses until the transfer ends.
				lock := filepath.Join(root, "agents", "builder", ".wake.lock")
				put(t, lock, []byte("x"))
				_, err := recoverSourceDial(ctx, root, tx, func(ctx context.Context, _, _ string, run func(context.Context, zaptx.Peer) error) error {
					return run(ctx, connect())
				})
				if err == nil || !strings.Contains(err.Error(), "--fix-wake-locks") || !strings.HasSuffix(err.Error(), " run amq-zap abort --root "+hookfile.ShellQuote(root)+" "+tx) {
					t.Fatalf("recover beside a crashed wake: %v", err)
				}
				mustOK(t, os.Remove(lock))
			}
			v, err := recoverSourceDial(ctx, root, tx, func(ctx context.Context, _, _ string, run func(context.Context, zaptx.Peer) error) error {
				return run(ctx, connect())
			})
			mustOK(t, err)
			active, err := zaptx.Read(dst.Root, tx)
			mustOK(t, err)
			if v.Phase != "acked" || v.Gate != zapgate.StateClosed || active.Phase != "active" || active.Gate != zapgate.StateOpen || active.Epoch != v.Epoch {
				t.Fatalf("source %+v destination %+v", v, active)
			}
			data, err := os.ReadFile(filepath.Join(dst.Control, "tx", tx+".jsonl"))
			mustOK(t, err)
			if bytes.Count(data, []byte(`"phase":"active"`)) != 1 {
				t.Fatal("expected one activation")
			}
			if point == "offer-lost" {
				if _, err := os.Stat(filepath.Join(dst.Control, "receive-"+tx+".partial-1")); !os.IsNotExist(err) {
					t.Fatalf("partial staging survived activation: %v", err)
				}
			}
		})
	}
}

func stopSourceAt(t *testing.T, point string, src preparedSource, peer resumePeer) {
	t.Helper()
	ctx, tx, root := t.Context(), src.hello.Tx, src.slot.Root
	_, err := peer.Hello(ctx, src.hello)
	mustOK(t, err)
	intent, err := sourceIntent(src.plan)
	mustOK(t, err)
	mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "fenced", Intent: intent}))
	if point == "closing" {
		gate := src.plan.Source
		gate.State, gate.Reason, gate.Generation = zapgate.StateClosing, zapgate.ReasonTransferFence, gate.Generation+1
		mustOK(t, zapgate.WriteGate(src.slot.Control, gate))
		return
	}
	mustOK(t, zaptx.FenceSource(src.marker, tx, src.plan.Source))
	if point == "seal-partial" {
		path := filepath.Join(src.slot.Control, "seal-"+tx)
		mustOK(t, os.Mkdir(path, 0700))
		put(t, filepath.Join(path, "root"), []byte("incomplete"))
		return
	}
	if point == "fenced" {
		return
	}

	// Only a fence without a sealed record needs Git. Later phases read an immutable seal.
	payloads := map[string][]byte{"root": []byte("archive"), "repo-0": []byte("export")}
	offer, stream := offerFor(t, tx, payloads)
	dir := filepath.Join(src.slot.Control, "seal-"+tx)
	for name, data := range payloads {
		put(t, filepath.Join(dir, name), data)
	}
	raw, err := json.Marshal(offer.Artifacts)
	mustOK(t, err)
	put(t, filepath.Join(dir, "manifest.json"), raw)
	mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "sealed", Digest: offer.ManifestDigest}))
	if point == "sealed" {
		return
	}

	mustOK(t, peer.Offer(ctx, offer, bytes.NewReader(stream)))
	if point == "offer-lost" {
		return
	}
	prep, err := peer.Prepared(ctx)
	mustOK(t, err)
	mustOK(t, zaptx.Append(root, tx, zaptx.Record{Phase: "prepared", Digest: prep.Digest, Nonce: prep.Nonce}))
}
