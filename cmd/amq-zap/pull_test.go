//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapprocess"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

func roundTripSlot(t *testing.T, name, peer string, local, remote bridge.HostKey) zapslot.Slot {
	t.Helper()
	slot := destinationSlot(t)
	// Model slots registered before any processes on this shared host. The
	// legacy writer check applies only to processes predating registration.
	slot.Created = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	slot.Workspace = filepath.Dir(slot.Root)
	slot.PeerHostID = peer
	slot.Incarnation = strings.Repeat(name, 32)
	dir := slot.Workspace
	t.Setenv("HOME", dir)
	put(t, filepath.Join(dir, ".amq", "zap.json"), []byte(`{"version":1,"env":"proj","root":"root","sessions":[],"repositories":[{"id":"app","anchor":".","worktrees":["tree"]}],"seats":["builder"],"tracker":{"kind":"none","remote":""}}`))
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", ".amq/zap.json"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "declare scope"}} {
		if out, err := zapTestGit(append([]string{"-C", dir}, args...)...); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	mustOK(t, bridge.WriteIdentity(slot.Root, local))
	put(t, bridge.HostIDPath(slot.Root), []byte(name+"\n"))
	mustOK(t, bridge.WriteTrusted(slot.Root, peer, remote.Private.Public().(ed25519.PublicKey), remote.Generation))
	host, err := xferv3.ParseHost(peer)
	mustOK(t, err)
	static, err := xferv3.StaticFromSeed(remote.Private.Seed())
	mustOK(t, err)
	pin, err := xferv3.NewPeer(host, nil, static.Public())
	mustOK(t, err)
	mustOK(t, xferv3.StorePeer(slot.Root, pin))
	if name == "a" {
		mustOK(t, fsq.EnsureAgentDirs(slot.Root, "builder"))
	}
	mustOK(t, zapslot.Add(slot))
	return slot
}

// The transfer boundary is the authenticated stdio pipe. Use the test binary
// as the companion so the child runs the same production command dispatcher.
func TestZapRoundTrip(t *testing.T) {
	boundary := slices.Index(os.Args, "--")
	if root, child := os.LookupEnv("ZAP_TEST_CHILD_ROOT"); child || boundary >= 0 {
		argv := os.Args[boundary+1:]
		validArgs := len(argv) == 5 || len(argv) == 7 && argv[5] == "--peer"
		if boundary < 0 || !validArgs || !slices.Equal(argv[1:5], []string{"serve", "--stdio", "--root", root}) ||
			root == "" || root != filepath.Join(os.Getenv("HOME"), "root") {
			t.Fatal("missing private child slot")
		}
		os.Exit(run(argv[1:]))
	}
	a, b, message := pushBeforeReturn(t)
	rel := "agents/builder/inbox/new/return.md"
	// Review found that a disconnect after Hello stranded the source at begin.
	var hello zaptx.Hello
	drop := errors.New("disconnect before hello_ok")
	err := zapwire.DialConfigured(t.Context(), a.Root, "b", func(ctx context.Context, p zaptx.Peer) error {
		h, err := p.(*zapwire.Conn).Pull(ctx, zaptx.Pull{Proto: zapwire.Protocol, Env: a.Env, DstSlot: a.Incarnation, Epoch: 1, Versions: zapwire.LocalVersions(version)})
		if err != nil {
			return err
		}
		hello = h
		return drop
	})
	if !errors.Is(err, drop) || hello.Tx == "" {
		t.Fatalf("did not reach pull hello: %v", err)
	}
	stdoutReader, stdoutWriter, err := os.Pipe()
	mustOK(t, err)
	oldStdout := os.Stdout
	os.Stdout = stdoutWriter
	code := run([]string{"pull", a.Env, "--from", "b"})
	os.Stdout = oldStdout
	mustOK(t, stdoutWriter.Close())
	pullOutput, err := io.ReadAll(stdoutReader)
	mustOK(t, err)
	mustOK(t, stdoutReader.Close())
	if code != 0 {
		t.Fatalf("pull retry exit %d", code)
	}
	if !bytes.Contains(pullOutput, []byte("displaced worktree copy: ")) || !bytes.Contains(pullOutput, []byte("amq-zap-displaced-"+hello.Tx)) {
		t.Fatalf("pull output lacks the activated displaced worktree path: %s", pullOutput)
	}
	result, err := zaptx.Read(a.Root, hello.Tx)
	mustOK(t, err)
	if result.Phase != "active" || result.Epoch != 2 {
		t.Fatalf("retry did not activate original transfer: %+v", result)
	}
	for path, want := range map[string][]byte{filepath.Join(a.Root, rel): message, filepath.Join(a.Workspace, "tree", "edit.txt"): []byte("return edit")} {
		got, err := os.ReadFile(path)
		mustOK(t, err)
		if !bytes.Equal(got, want) {
			t.Fatalf("returned bytes differ: %s", path)
		}
	}
	ga, _, err := zapgate.Status(a.Root)
	mustOK(t, err)
	gb, _, err := zapgate.Status(b.Root)
	mustOK(t, err)
	if ga.State != zapgate.StateOpen || gb.State != zapgate.StateClosed || gb.Reason != zapgate.ReasonSurrendered {
		t.Fatalf("gates A=%+v B=%+v", ga, gb)
	}
}

// Two pulls previously passed the same slot precheck and fenced both hosts.
func TestPullRefusesOccupiedSlotBeforePrecheck(t *testing.T) {
	slot := destinationSlot(t)
	t.Setenv("HOME", filepath.Dir(slot.Root))
	mustOK(t, zapslot.Add(slot))
	f, err := os.OpenFile(filepath.Join(slot.Control, "pull.lock"), os.O_CREATE|os.O_RDWR, 0600)
	mustOK(t, err)
	defer func() { _ = f.Close() }()
	held, err := lock.TryLock(f)
	if err != nil || !held {
		t.Fatalf("occupy slot: %v", err)
	}
	peer, err := xferv3.ParseHost(slot.PeerHostID)
	mustOK(t, err)
	if _, err := pullTransfer(t.Context(), slot.Env, peer); !errors.Is(err, zaptx.ErrBusy) {
		t.Fatalf("second pull: %v", err)
	}
}

// The moved queue names its new computer and the command that returns it, and a
// changed closed copy names the restore step (agent-message-queue-e4g4).
func TestSurrenderedCommandsWorkOnCurrentComputer(t *testing.T) {
	a, _, _ := pushBeforeReturn(t)
	statusShows := func(want string) {
		t.Helper()
		code, text := runPrinted(t, "status", "--root", a.Root)
		if code != 0 || !strings.Contains(text, "the project is now on b. To bring it back, "+want+"\n") {
			t.Fatalf("status exit %d: %s", code, text)
		}
	}
	statusShows("run amq-zap pull proj --from b")

	put(t, filepath.Join(a.Workspace, "tree", "parked-edit"), []byte("keep this copy"))
	peer, err := xferv3.ParseHost(a.PeerHostID)
	mustOK(t, err)
	_, err = pullTransfer(t.Context(), a.Env, peer)
	if err == nil || !strings.Contains(err.Error(), "PARKED_DIVERGED") {
		t.Fatalf("parked pull error = %v", err)
	}
	if !strings.Contains(err.Error(), "Resolve PARKED_DIVERGED") || !strings.Contains(err.Error(), "amq-zap pull proj --from b") || strings.Contains(err.Error(), "amq-zap recover") {
		t.Fatalf("parked pull remedy = %v", err)
	}

	// Regression: agent-message-queue-e4g4. Only the computer with a dial can
	// start a transfer, and the other one named a pull that always failed.
	dial, err := bridge.DialConfigPath(a.Root, "b")
	mustOK(t, err)
	mustOK(t, os.Remove(dial))
	statusShows("run this on b: amq-zap push proj --to a")
}

// Review of #2971 found that a refused pull named an option that pull does not
// have, and not the computer where the file must change
// (agent-message-queue-ze5t).
func TestPullMembershipRefusalNamesItsOwnSteps(t *testing.T) {
	a, b, _ := pushBeforeReturn(t)
	peer, err := xferv3.ParseHost(a.PeerHostID)
	mustOK(t, err)
	work := filepath.Join(b.Root, "work")
	mustOK(t, fsq.EnsureRootDirs(work))
	mustOK(t, fsq.EnsureAgentDirs(work, "buzz"))
	const next = "\nThe source computer is b. Settle this there, then run here: amq-zap pull proj --from b"
	config := filepath.Join(b.Workspace, "tree", "meta", "config.json")
	for _, tc := range []struct{ sessions, seats, want string }{
		{`[]`, `["builder"]`, `MEMBERSHIP: on the source computer: undeclared session "work": add "work" to "sessions" in .amq/zap.json and commit the file, also when the session is not used` + next},
		{`["work","old"]`, `["builder"]`, `MEMBERSHIP: on the source computer: declared session "old" is not in the queue: remove "old" from "sessions" in .amq/zap.json and commit the file` + next},
		{`["work"]`, `["builder"]`, `MEMBERSHIP: on the source computer: undeclared mailbox "buzz": add "buzz" to "seats" in .amq/zap.json and commit the file, also when the seat is not used; if no agent uses this mailbox, also send its handoff; a later pull prints the amq send command for it` + next},
		{`["work"]`, `["builder","buzz"]`, `HANDOFF_MISSING: on the source computer, in its project folder: session/work:buzz: send a handoff with amq send --root 'root/work' --me buzz --to buzz --allow-self --kind status --notify passive --labels zap-handoff --body 'Continue the saved work of this seat after the transfer.'`},
		// Review of #2984: the refusal of an AMQ root in a worktree did not say
		// what to settle there.
		{`["work"]`, `["builder","buzz"]`, `MEMBERSHIP: on the source computer: worktree "tree" is an AMQ root, and a queue does not move as a worktree: remove "tree" from "worktrees" in .amq/zap.json and commit the file, or move the queue out of that worktree` + next},
	} {
		if strings.Contains(tc.want, "is an AMQ root") {
			put(t, config, []byte("{}"))
			mustOK(t, os.Mkdir(filepath.Join(b.Workspace, "tree", "agents"), 0700))
		}
		put(t, filepath.Join(b.Workspace, ".amq", "zap.json"), []byte(`{"version":1,"env":"proj","root":"root","sessions":`+tc.sessions+`,"repositories":[{"id":"app","anchor":".","worktrees":["tree"]}],"seats":`+tc.seats+`,"tracker":{"kind":"none","remote":""}}`))
		if out, err := zapTestGit("-C", b.Workspace, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-q", "--allow-empty", "-am", "declare scope"); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if _, err := pullTransfer(t.Context(), a.Env, peer); err == nil || err.Error() != tc.want {
			t.Fatalf("got  %v\nwant %s", err, tc.want)
		}
	}
}

func pushPair(t *testing.T) (zapslot.Slot, zapslot.Slot) {
	t.Helper()
	aKey, err := bridge.GenerateHostKey("alpha")
	mustOK(t, err)
	bKey, err := bridge.GenerateHostKey("beta")
	mustOK(t, err)
	b := roundTripSlot(t, "b", "a", bKey, aKey)
	a := roundTripSlot(t, "a", "b", aKey, bKey)
	if out, err := zapTestGit("-C", a.Workspace, "worktree", "add", "-b", "side", "tree"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	exe, err := os.Executable()
	mustOK(t, err)
	cfg, err := bridge.NewDialConfig(a.Root, "b", b.Root, "/bin/amq-bridge", []string{"/usr/bin/env", "HOME=" + b.Workspace, "ZAP_TEST_CHILD_ROOT=" + b.Root, exe, "-test.run=^TestZapRoundTrip$", "--"}, time.Minute, time.Second)
	mustOK(t, err)
	_, err = bridge.SaveDialConfig(cfg)
	mustOK(t, err)
	return a, b
}

func pushBeforeReturn(t *testing.T) (zapslot.Slot, zapslot.Slot, []byte) {
	t.Helper()
	a, b := pushPair(t)
	if code := run([]string{"push", a.Env, "--to", "b", "--no-handoff", "builder"}); code != 0 {
		t.Fatalf("push exit %d", code)
	}
	message, err := (format.Message{Header: format.Header{ID: "return", From: "builder", To: []string{"builder"}, Thread: "work/return", Kind: format.KindStatus, Labels: []string{"zap-handoff"}, Created: time.Now().UTC().Format(time.RFC3339Nano)}, Body: "new on b"}).Marshal()
	mustOK(t, err)
	func() {
		admission, err := zapgate.Admit(b.Root)
		mustOK(t, err)
		defer admission.Release()
		id, err := fsq.SnapshotDeliveryRoot(b.Root)
		mustOK(t, err)
		root, err := fsq.OpenDeliveryRoot(b.Root, id)
		mustOK(t, err)
		defer func() { _ = root.Close() }()
		_, err = fsq.DeliverToInbox(root, "builder", "return.md", message)
		mustOK(t, err)
	}()
	put(t, filepath.Join(b.Workspace, "tree", "edit.txt"), []byte("return edit"))

	return a, b, message
}

func interruptPull(t *testing.T, ctx context.Context, a zapslot.Slot, d *destination, cfg zapwire.ServerConfig, cancelAtOffer context.CancelFunc) (string, error) {
	t.Helper()
	peer, err := xferv3.ParseHost(a.PeerHostID)
	mustOK(t, err)
	var tx string
	err = zapwire.DialConfigured(ctx, a.Root, a.PeerHostID, func(ctx context.Context, p zaptx.Peer) error {
		conn := p.(*zapwire.Conn)
		h, err := conn.Pull(ctx, zaptx.Pull{Proto: zapwire.Protocol, Env: a.Env, DstSlot: a.Incarnation, Epoch: 1, Versions: cfg.Versions})
		if err != nil {
			return err
		}
		tx = h.Tx
		if cancelAtOffer != nil {
			cfg.PreflightOffer = func(zaptx.Offer) error {
				// CI 49245712397: returning a refusal before the dial closes
				// lets the source abort. It waits for offer_ok, so no frame
				// can arrive while we wait for the transport to close.
				cancelAtOffer()
				_, _, err := conn.ReadRequest()
				if !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrClosed) {
					return fmt.Errorf("expected closed pull transport, got %w", err)
				}
				return context.Canceled
			}
		}
		return conn.ReceivePull(ctx, peer, cfg, h)
	})
	mustOK(t, d.Close())
	return tx, err
}

// Review found that a lost pull offer made the source attempt a push handshake.
func TestPullSourceDirectsRecoveryToCaller(t *testing.T) {
	if os.Getenv("ZAP_TEST_OLD_WRITER") != "" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	a, b, _ := pushBeforeReturn(t)
	ctx, cancel := context.WithCancel(zapCommandContext())
	defer cancel()
	d := newDestination(ctx, a)
	d.pull = true
	tx, err := interruptPull(t, ctx, a, d, destinationConfig(d), cancel)
	if !errors.Is(err, context.Canceled) || tx == "" {
		t.Fatalf("expected interrupted pull, got %q, %v", tx, err)
	}
	t.Setenv("HOME", b.Workspace)
	v, err := zaptx.Read(b.Root, tx)
	mustOK(t, err)
	if v.Phase != "sealed" {
		t.Fatalf("expected sealed source, got %+v", v)
	}
	_, err = recoverSourceDial(t.Context(), b.Root, tx, func(context.Context, string, string, func(context.Context, zaptx.Peer) error) error {
		t.Fatal("pull source dialed the caller")
		return nil
	})
	want := "UNSETTLED_STATE: on a, run amq-zap recover --slot " + b.Env + " " + tx
	if err == nil || err.Error() != want || v.Next != "recover-on-peer" {
		t.Fatalf("source recovery = %v, status %+v, want %s", err, v, want)
	}
	// Review of agent-message-queue-e4g4: during a transfer the plain status
	// named neither the transfer nor a next step, and then it waited for the
	// lock of the running transfer.
	controls := map[string]string{a.Root: a.Control, b.Root: b.Control}
	for root, step := range map[string]string{
		a.Root: "run amq-zap recover --root " + hookfile.ShellQuote(a.Root) + " " + tx,
		b.Root: "run this on a: amq-zap recover --slot " + b.Env + " " + tx,
	} {
		held, err := os.OpenFile(filepath.Join(controls[root], zapgate.ControlLockName), os.O_RDWR, 0)
		mustOK(t, err)
		mustOK(t, lock.Lock(held))
		waited := time.AfterFunc(5*time.Second, func() { _ = lock.Unlock(held) })
		code, text := runPrinted(t, "status", "--root", root)
		if !waited.Stop() {
			t.Fatal("status waited for the running transfer")
		}
		mustOK(t, held.Close())
		if code != 0 || !strings.Contains(text, "Transfer "+tx+" is not finished. If its command does not run any more, "+step+"\n") {
			t.Fatalf("status during a transfer: exit %d, %s, want %s", code, text, step)
		}
	}
	// Review found a permanently lost caller left the pull source fenced
	// with neither a grant to reclaim nor an abort to settle.
	t.Run("source can settle when the caller is lost", func(t *testing.T) {
		_, err := zapslot.InspectRecovery(b.Root, b.Env, "")
		var pending *zaptx.PendingRecovery
		if !errors.As(err, &pending) || pending.Tx != tx {
			t.Fatalf("reclaim before abort: %v", err)
		}
		lost := errors.New("caller unreachable")
		err = abortSourceDial(t.Context(), b.Root, tx, func(context.Context, string, string, func(context.Context, zaptx.Peer) error) error {
			return lost
		})
		if !errors.Is(err, lost) || !strings.Contains(err.Error(), "--settle-local") || !v.CanAbort() {
			t.Fatalf("abort on source: %v, status %+v", err, v)
		}
		pendingView, err := zaptx.Read(b.Root, tx)
		mustOK(t, err)
		if pendingView.Phase != "aborting" || pendingView.Next != "abort" {
			t.Fatalf("pending abort: %+v", pendingView)
		}
		e, err := zaptx.InspectLocalAbort(b.Root, tx)
		mustOK(t, err)
		mustOK(t, zaptx.SettleLocalAbort(b.Root, e))
		v, err := zaptx.Read(b.Root, tx)
		mustOK(t, err)
		if v.Phase != "aborted" || v.Next != "none" || v.Gate != zapgate.StateOpen {
			t.Fatalf("after local settlement: %+v", v)
		}
		_, err = zapslot.InspectRecovery(b.Root, b.Env, "")
		if err == nil || err.Error() != "this host already owns "+b.Env {
			t.Fatalf("reclaim after settlement: %v", err)
		}
	})
	// A login service that a push accepted after the first fence still blocked
	// every pull from the same slot (agent-message-queue-bfgy).
	t.Run("a fenced source does not check old writers again", func(t *testing.T) {
		exe, err := os.Executable()
		mustOK(t, err)
		data, err := os.ReadFile(exe)
		mustOK(t, err)
		old := filepath.Join(t.TempDir(), "amq-old")
		mustOK(t, os.WriteFile(old, data, 0700))
		cmd := exec.Command(old, "-test.run=^TestPullSourceDirectsRecoveryToCaller$")
		cmd.Env = append(os.Environ(), "ZAP_TEST_OLD_WRITER=1")
		stdin, err := cmd.StdinPipe()
		mustOK(t, err)
		mustOK(t, cmd.Start())
		defer func() { _ = stdin.Close(); _ = cmd.Wait() }()

		slot := b
		slot.Created = time.Now().Add(time.Hour).UTC().Round(0)
		raw, err := json.Marshal(slot)
		mustOK(t, err)
		put(t, filepath.Join(slot.Control, zapslot.SlotFilename), raw)
		var unresolved *zapprocess.WritersUnresolvedError
		if err := zapprocess.CheckWriters(t.Context(), slot.Root, slot.Created); !errors.As(err, &unresolved) {
			t.Fatalf("old writer is not visible: %v", err)
		}
		cfg := zapwire.ServerConfig{Versions: zapwire.LocalVersions(version)}
		configurePullSource(t.Context(), &cfg, slot)
		hello, err := cfg.AuthorizePull("a", zaptx.Pull{Proto: zapwire.Protocol, Env: slot.Env, DstSlot: a.Incarnation, Epoch: 1, Versions: cfg.Versions})
		if err != nil || hello.Epoch != 2 {
			t.Fatalf("repeated pull: %+v, %v", hello, err)
		}
	})
}

// Review found that losing the grant left both slots fenced because only
// the destination had a dial route back to the source.
func TestPullRecoverReplaysLostGrant(t *testing.T) {
	a, b, _ := pushBeforeReturn(t)
	ctx := zapCommandContext()
	d := newDestination(ctx, a)
	d.pull = true
	cfg := destinationConfig(d)
	drop := errors.New("disconnect before receiving grant")
	cfg.Grant = func(zaptx.Grant) error { return drop }
	tx, err := interruptPull(t, ctx, a, d, cfg, nil)
	if !errors.Is(err, drop) {
		t.Fatalf("did not reach grant: %v", err)
	}
	check := func(slot zapslot.Slot, phase string, terminal bool) {
		t.Helper()
		v, err := zaptx.Read(slot.Root, tx)
		mustOK(t, err)
		if v.Phase != phase || v.Epoch != 2 || terminal && v.Next != "none" {
			t.Fatalf("want %s at epoch 2, got %+v", phase, v)
		}
		if terminal {
			data, err := os.ReadFile(filepath.Join(slot.Control, "tx", tx+".jsonl"))
			mustOK(t, err)
			if n := bytes.Count(data, []byte(`"phase":"granted"`)); n != 1 {
				t.Fatalf("%s recorded %d grants", phase, n)
			}
		}
	}
	check(a, "prepared", false)
	check(b, "granted", false)
	if code := run([]string{"recover", "--root", a.Root, tx}); code != 0 {
		t.Fatalf("recover exit %d", code)
	}
	check(a, "active", true)
	check(b, "acked", true)
	// Review found the caller remedy also blocked local terminal cleanup.
	t.Setenv("HOME", b.Workspace)
	if code := run([]string{"recover", "--root", b.Root, tx}); code != 0 {
		t.Fatalf("local recovery on the pull source exited %d", code)
	}
	check(b, "acked", true)
}
