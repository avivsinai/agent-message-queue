//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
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
func (p resumePeer) Ack(_ context.Context, tx string) error   { return p.d.Ack(tx) }
func (p resumePeer) Abort(_ context.Context, tx string) error { return p.d.Abort(tx) }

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
			// Review of agent-message-queue-1frk: without the other computer,
			// recover named no next step.
			_, err := recoverSourceDial(ctx, root, tx, func(context.Context, string, string, func(context.Context, zaptx.Peer) error) error { return io.EOF })
			if !errors.Is(err, io.EOF) || !strings.HasSuffix(err.Error(), " run amq-zap abort --root "+hookfile.ShellQuote(root)+" "+tx) {
				t.Fatalf("recover without the other computer: %v", err)
			}
			if point == "fenced" {
				// Review of agent-message-queue-1frk: recover named the wake repair
				// first, which refuses until the transfer ends.
				lock := filepath.Join(root, "agents", "builder", ".wake.lock")
				put(t, lock, []byte("x"))
				_, err = recoverSourceDial(ctx, root, tx, func(ctx context.Context, _, _ string, run func(context.Context, zaptx.Peer) error) error {
					return run(ctx, connect())
				})
				if err == nil || !strings.Contains(err.Error(), " run amq-zap abort --root "+hookfile.ShellQuote(root)+" "+tx+"; then: ") || !strings.HasSuffix(err.Error(), " --fix-wake-locks") {
					t.Fatalf("recover beside a crashed wake: %v", err)
				}
				mustOK(t, os.Remove(lock))
				// Review of the same correction: recover named amq send first, which
				// the closed queue refuses.
				_, missing := selectHandoffs(nil, []zapstate.Handoff{{Root: "base", Seat: "builder"}}, time.Time{}, false, nil, root)
				if err := nameAbort(root, tx, missing); !strings.HasSuffix(err.Error(), " run amq-zap abort --root "+hookfile.ShellQuote(root)+" "+tx+"; then: "+missing.Error()) {
					t.Fatalf("recover without a handoff: %v", err)
				}
				// Review of #2984: a mailbox that arrived before the queue closed lost
				// the option for an unused mailbox. A changed scope also needs a new push.
				buzz := filepath.Join(root, "agents", "buzz")
				mustOK(t, os.MkdirAll(filepath.Join(buzz, "inbox", "new"), 0700))
				_, err = recoverSourceDial(ctx, root, tx, func(ctx context.Context, _, _ string, run func(context.Context, zaptx.Peer) error) error {
					return run(ctx, connect())
				})
				if err == nil || !strings.Contains(err.Error(), "so first run amq-zap abort --root "+hookfile.ShellQuote(root)+" "+tx+"; then: MEMBERSHIP: undeclared mailbox ") || !strings.HasSuffix(err.Error(), "also give plan and push --no-handoff buzz") {
					t.Fatalf("recover beside a new mailbox: %v", err)
				}
				mustOK(t, os.RemoveAll(buzz))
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

// Review of agent-message-queue-1frk: after the owner settled a push without the
// other computer, no command ended it there when that computer came back.
func TestSettledPushEndsWhenOtherComputerReturns(t *testing.T) {
	for _, point := range []string{"begin", "prepared", "moved"} {
		t.Run(point, func(t *testing.T) {
			ctx, home := t.Context(), t.TempDir()
			t.Setenv("HOME", home)
			dst := destinationSlot(t)
			dst.PeerHostID = "source"
			mustOK(t, zapslot.Add(dst))
			t.Setenv("HOME", t.TempDir())
			src := resumeFixture(t, dst, "sealed")
			tx, root := src.hello.Tx, src.slot.Root
			dials := 0
			back := func(ctx context.Context, _, peer string, run func(context.Context, zaptx.Peer) error) error {
				dials++
				if peer != "" && peer != src.slot.PeerHostID {
					t.Fatalf("dialed %s", peer)
				}
				d := newDestination(ctx, dst)
				d.withPreparer(&fakePreparer{control: dst.Control})
				defer func() { _ = d.Close() }()
				return run(ctx, resumePeer{t: t, home: home, d: d})
			}
			gone := func(context.Context, string, string, func(context.Context, zaptx.Peer) error) error { return io.EOF }
			mustOK(t, back(ctx, "", "", func(_ context.Context, p zaptx.Peer) error {
				stop := "sealed" // The destination stays at begin.
				if point != "begin" {
					stop = "prepared"
				}
				stopSourceAt(t, stop, src, p.(resumePeer))
				return nil
			}))
			if v, err := zaptx.Read(dst.Root, tx); err != nil || (v.Phase == "begin") != (point == "begin") || v.Gate != zapgate.StateClosed {
				t.Fatalf("destination %+v: %v", v, err)
			}
			if err := abortSourceDial(ctx, root, tx, gone); !errors.Is(err, io.EOF) {
				t.Fatalf("abort without the other computer: %v", err)
			}
			evidence, err := zaptx.InspectLocalAbort(root, tx)
			mustOK(t, err)
			mustOK(t, zaptx.SettleLocalAbort(root, evidence))
			settled, _, err := zapgate.Status(root)
			mustOK(t, err)

			// Review: with another version, the refusal did not name the cause.
			if err := back(ctx, "", "", func(ctx context.Context, p zaptx.Peer) error {
				older := src.hello
				older.Versions = zapwire.LocalVersions("0.0.1")
				_, err := p.Hello(ctx, older)
				return err
			}); err == nil || !strings.HasPrefix(err.Error(), "VERSION_MISMATCH: ") {
				t.Fatalf("hello of another version: %v", err)
			}
			want := " When " + src.slot.PeerHostID + " is back and its status shows this transfer, run amq-zap recover --root " + hookfile.ShellQuote(root) + " " + tx
			if code, text := runPrinted(t, "status", "--root", root); code != 0 || !strings.HasSuffix(text, want+"\n") {
				t.Fatalf("status after the settlement: exit %d, %s", code, text)
			}
			seen, err := zaptx.Observe(src.marker, settled)
			mustOK(t, err)
			refusal := &zapwire.Refusal{Code: "UNSETTLED_STATE", Line: "local transfer journal is unsettled"}
			if err := nameSettled(root, src.slot.PeerHostID, seen, refusal); !strings.HasSuffix(err.Error(), want) {
				t.Fatalf("refusal of the next push: %v", err)
			}
			if _, err := recoverSourceDial(ctx, root, tx, gone); !errors.Is(err, io.EOF) || !strings.HasSuffix(err.Error(), want) {
				t.Fatalf("recover before the return: %v", err)
			}
			// Review: with another computer in the slot, status named that one and
			// recover named only itself.
			other := src.slot
			other.PeerHostID = "hostc"
			mustOK(t, zapslot.Remove(other.Env))
			mustOK(t, zapslot.Add(other))
			if code, text := runPrinted(t, "status", "--root", root); code != 0 || !strings.HasSuffix(text, want+"\n") {
				t.Fatalf("status with another computer in the slot: exit %d, %s", code, text)
			}
			_, err = recoverSourceDial(ctx, root, tx, back)
			if err == nil || !strings.Contains(err.Error(), " --peer "+src.slot.PeerHostID+"; then: amq-zap recover ") {
				t.Fatalf("recover with another computer in the slot: %v", err)
			}
			// Review of #2976: slot remove refuses a queue that is not open, and
			// recover did not say so, here and with another queue below.
			mustOK(t, zapgate.Pause(root))
			_, paused := recoverSourceDial(ctx, root, tx, back)
			if paused == nil || paused.Error() != strings.Replace(err.Error(), " there, run ", " there, open that queue (amq-zap status --root "+hookfile.ShellQuote(root)+" shows its state), then run ", 1) {
				t.Fatalf("recover with a paused queue: %v", paused)
			}
			mustOK(t, zapgate.Resume(root))
			resumed, _, statusErr := zapgate.Status(root)
			mustOK(t, statusErr)
			settled = resumed
			if point == "moved" {
				// The queue moves to that computer. It then stays in the slot, and the
				// first one still waits.
				recordGrant(t, other, true)
				if code, text := runPrinted(t, "status", "--root", root); code != 0 || !strings.Contains(text, "the project is now on hostc.") || !strings.HasSuffix(text, want+"\n") {
					t.Fatalf("status after the move: exit %d, %s", code, text)
				}
				settled, _, err = zapgate.Status(root)
				mustOK(t, err)
			} else {
				_, printed, _ := strings.Cut(err.Error(), "To end it there, run ")
				commands := strings.Split(strings.ReplaceAll(printed, "'", ""), "; then: ")
				if code := run(strings.Fields(commands[0])[1:]); code != 0 {
					t.Fatalf("%s: exit %d", commands[0], code)
				}
				// Review of agent-message-queue-4mm3: without a slot, recover named only
				// itself.
				_, err = recoverSourceDial(ctx, root, tx, back)
				if err == nil {
					t.Fatal("recover without a slot")
				}
				unregistered := err.Error()
				// Review of agent-message-queue-b250: with another queue under the name,
				// recover blamed the first computer and named only itself.
				taken := destinationSlot(t)
				mustOK(t, zapslot.Add(taken))
				_, err = recoverSourceDial(ctx, root, tx, back)
				if err == nil || err.Error() != strings.NewReplacer(" is not registered,", " now belongs to the queue "+hookfile.ShellQuote(taken.Root)+",", " as DIR, run ", " as DIR, run "+commands[0]+"; then: ").Replace(unregistered) {
					t.Fatalf("recover with another queue under the name: %v", err)
				}
				mustOK(t, zapgate.Pause(taken.Root))
				_, paused = recoverSourceDial(ctx, root, tx, back)
				if paused == nil || paused.Error() != strings.Replace(err.Error(), " as DIR, run ", " as DIR, open that queue (amq-zap status --root "+hookfile.ShellQuote(taken.Root)+" shows its state), then run ", 1) {
					t.Fatalf("recover with a paused queue under the name: %v", paused)
				}
				mustOK(t, zapgate.Resume(taken.Root))
				mustOK(t, zapslot.Remove(taken.Env))
				_, printed, _ = strings.Cut(unregistered, " is not registered, and the transfer was to "+src.slot.PeerHostID+". To end it there, with the project folder as DIR, run ")
				add, _, _ := strings.Cut(strings.ReplaceAll(printed, "'", ""), "; then: amq-zap recover ")
				if add != strings.ReplaceAll(commands[1], other.Workspace, "DIR") {
					t.Fatalf("recover without a slot: %s", unregistered)
				}
				if code := run(strings.Fields(commands[1])[1:]); code != 0 {
					t.Fatalf("%s: exit %d", commands[1], code)
				}
				// Review of #2976: after a fork of another queue retired the name,
				// recover blamed a reclaim.
				home := os.Getenv("HOME")
				t.Setenv("HOME", t.TempDir())
				forked := destinationSlot(t)
				mustOK(t, zapslot.Add(forked))
				recordGrant(t, forked, true)
				evidence, err := zapslot.InspectRecovery(forked.Root, forked.Env, "copy")
				mustOK(t, err)
				if code := runConfirmedRecovery([]string{"fork", "--root", forked.Root, forked.Env, "--as", "copy"}, strings.NewReader(evidence.LossText()+"\n"), io.Discard); code != 0 {
					t.Fatalf("fork: exit %d", code)
				}
				if _, err := recoverSourceDial(ctx, root, tx, back); err == nil || !strings.HasPrefix(err.Error(), "SUPERSEDED: a fork of another queue retired the name "+forked.Env+", ") {
					t.Fatalf("recover after a fork retired the name: %v", err)
				}
				t.Setenv("HOME", home)
				// Review of agent-message-queue-b250: without its record, a registered
				// slot was called not registered.
				record := filepath.Join(src.slot.Control, zapslot.SlotFilename)
				mustOK(t, os.Rename(record, record+".lost"))
				if _, err := recoverSourceDial(ctx, root, tx, back); err == nil || !strings.Contains(err.Error(), hookfile.ShellQuote(record)+" is missing; ") {
					t.Fatalf("recover without the slot record: %v", err)
				}
				mustOK(t, os.Rename(record+".lost", record))
			}

			// The second recovery has nothing left to do and needs no peer.
			dials = 0
			for range 2 {
				_, err = recoverSourceDial(ctx, root, tx, back)
				mustOK(t, err)
			}
			after, _, err := zapgate.Status(root)
			mustOK(t, err)
			if after != settled || dials != 1 {
				t.Fatalf("source gate %+v, want %+v; dials %d", after, settled, dials)
			}
			if v, err := zaptx.Read(dst.Root, tx); err != nil || v.Phase != "aborted" || v.Next != "none" || v.Gate != zapgate.StateOpen {
				t.Fatalf("destination after the recovery %+v: %v", v, err)
			}
			for _, r := range []string{root, dst.Root} {
				_, err := zaptx.NextHistory(r)
				mustOK(t, err)
			}
			if code, text := runPrinted(t, "status", "--root", root); code != 0 || strings.Contains(text, tx) {
				t.Fatalf("status after the recovery: exit %d, %s", code, text)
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
