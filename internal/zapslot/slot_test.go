//go:build darwin || linux

package zapslot

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// tempDir is canonical: the temporary folder of macOS is behind a link.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func newSlot(t *testing.T) Slot {
	t.Helper()
	base := tempDir(t)
	root := filepath.Join(base, "root")
	workspace := filepath.Join(base, "workspace")
	for _, path := range []string{root, workspace, filepath.Join(base, "control")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	return Slot{Version: 1, Env: "project-a", Root: root, RootIdentity: identity, Workspace: workspace,
		Control: filepath.Join(base, "control"), PeerHostID: "hosta",
		Incarnation: "0123456789abcdef0123456789abcdef", Created: time.Now().UTC()}
}

func TestSlotLifecycle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newSlot(t)
	if err := Add(s); err != nil {
		t.Fatal(err)
	}
	got, err := Load(s.Env)
	if err != nil || got.Root != s.Root || got.Workspace != s.Workspace {
		t.Fatalf("load: %+v, %v", got, err)
	}
	s.RootIdentity = "not-the-identity"
	if err := Add(s); !errors.Is(err, ErrExists) || !strings.HasSuffix(err.Error(), "; nothing to do") {
		t.Fatalf("duplicate add: %v", err)
	}
	listed, err := List()
	if err != nil || len(listed) != 1 {
		t.Fatalf("list: %v, %v", listed, err)
	}
	if err := Remove(s.Env); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Root, "meta", zapgate.MarkerName)); err != nil {
		t.Fatalf("binding was not retained: %v", err)
	}
}

func TestSlotInterruptedPublication(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newSlot(t)
	for _, dir := range []string{filepath.Join(s.Root, "meta"), s.Control} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	marker := mustJSON(t, zapgate.Marker{Env: s.Env, Incarnation: s.Incarnation, Control: s.Control, RootPath: s.Root, RootToken: s.RootIdentity})
	if err := os.WriteFile(zapgate.BindingPath(s.Root), marker, 0600); err != nil {
		t.Fatal(err)
	}
	gate := mustJSON(t, zapgate.Gate{State: zapgate.StateOpen, Env: s.Env, Incarnation: s.Incarnation})
	if err := os.WriteFile(filepath.Join(s.Control, zapgate.GateName), gate, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := fsq.WriteStateFile(s.Control, SlotFilename, mustJSON(t, s), 0600); err != nil {
		t.Fatal(err)
	}
	retry := s
	retry.Incarnation = strings.Repeat("f", 32)
	retry.Created = s.Created.Add(time.Hour)
	if err := Add(retry); err != nil {
		t.Fatalf("resume interrupted publication with CLI-generated identity: %v", err)
	}
	loaded, err := Load(s.Env)
	if err != nil || loaded != s {
		t.Fatalf("recovered slot = %+v, %v; stored = %+v", loaded, err, s)
	}
	if err := Add(s); !errors.Is(err, ErrExists) {
		t.Fatalf("published add = %v, want %v", err, ErrExists)
	}
}

func TestSlotAddSerializesEnvironment(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a, b := newSlot(t), newSlot(t)
	b.Env = a.Env
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, s := range []Slot{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- Add(s)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	var succeeded, exists int
	for err := range errs {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrExists):
			exists++
		default:
			t.Errorf("concurrent add: %v", err)
		}
	}
	if succeeded != 1 || exists != 1 {
		t.Fatalf("success=%d exists=%d, want one each", succeeded, exists)
	}
	bound := 0
	for _, s := range []Slot{a, b} {
		if _, present, err := zapgate.LoadMarker(s.Root); err != nil {
			t.Fatal(err)
		} else if present {
			bound++
		}
	}
	if bound != 1 {
		t.Fatalf("bound roots=%d, want 1", bound)
	}
}

func TestSlotRemoveChecksPendingJournal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newSlot(t)
	if err := Add(s); err != nil {
		t.Fatal(err)
	}
	tx := "0123456789abcdef0123456789abcdef"
	h := zaptx.Hello{Proto: 1, Tx: tx, Env: s.Env, SrcSlot: s.Incarnation, DstSlot: "remote", Role: zaptx.Destination, Epoch: 1, Predecessor: strings.Repeat("a", 64), Nonce: strings.Repeat("b", 32)}
	if err := zaptx.Start(s.Root, "peer", h, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		return zaptx.Slot{Env: s.Env, Local: s.Incarnation, Remote: "remote", Role: zaptx.Source, Peer: "peer"}, zaptx.History{GrantHash: h.Predecessor}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := Remove(s.Env); err == nil {
		t.Fatal("pending journal allowed removal")
	}
	if err := zaptx.Append(s.Root, tx, zaptx.Record{Phase: "aborted", Reason: "operator abort"}); err != nil {
		t.Fatal(err)
	}
	if err := Remove(s.Env); err != nil {
		t.Fatalf("completed journal prevented removal: %v", err)
	}
}

// reclaimed gives the slot a transfer history: the queue moved to the peer at
// epoch 1 and this host took it back.
func reclaimed(t *testing.T, s Slot) Slot {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	tx, remote := strings.Repeat("1", 32), strings.Repeat("b", 32)
	h := zaptx.Hello{Proto: 1, Tx: tx, Env: s.Env, SrcSlot: s.Incarnation, DstSlot: remote, Role: zaptx.Destination, Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
	begin := zaptx.Begin{Env: s.Env, Role: zaptx.Source, SrcSlot: s.Incarnation, DstSlot: remote, Peer: s.PeerHostID, Epoch: 1, Predecessor: h.Predecessor, Nonce: h.Nonce}
	g, marker, err := zapgate.Status(s.Root)
	must(err)
	must(zaptx.Start(s.Root, s.PeerHostID, h, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		return zaptx.Slot{Env: s.Env, Local: s.Incarnation, Remote: remote, Role: zaptx.Source, Peer: s.PeerHostID}, zaptx.History{GrantHash: h.Predecessor}, nil
	}))
	must(zaptx.Append(s.Root, tx, zaptx.Record{Phase: "fenced"}))
	must(zaptx.FenceSource(marker, tx, g))
	prepared := zaptx.Prepared{Tx: tx, Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32)}
	for _, r := range []zaptx.Record{
		{Phase: "sealed", Digest: prepared.Digest},
		{Phase: "prepared", Digest: prepared.Digest, Nonce: prepared.Nonce},
		{Phase: "granted", GrantHash: zaptx.GrantDigest(tx, begin, prepared)},
		{Phase: "acked"},
	} {
		must(zaptx.Append(s.Root, tx, r))
	}
	must(zaptx.FinishSource(s.Root, tx))
	evidence, err := InspectRecovery(s.Root, s.Env, "")
	must(err)
	recovered, err := RecoverOwnership(s.Root, s.Env, "", evidence, strings.Repeat("e", 32), time.Now().UTC(), time.Now().UTC())
	must(err)
	// The gate that the discharge of the recovery writes.
	g, _, err = zapgate.Status(s.Root)
	must(err)
	g.State, g.Reason, g.Generation = zapgate.StateOpen, "", g.Generation+1
	must(zapgate.WriteGate(s.Control, g))
	return recovered
}

// interruptReclaim registers the queue and puts back the gate that the
// recovery in reclaimed replaced, as if it stopped before that last write.
func interruptReclaim(t *testing.T, s *Slot) {
	t.Helper()
	if err := Add(*s); err != nil {
		t.Fatal(err)
	}
	g, _, err := zapgate.Status(s.Root)
	if err != nil {
		t.Fatal(err)
	}
	g.State, g.Reason, g.Generation = zapgate.StateClosed, zapgate.ReasonSurrendered, g.Generation-2
	g.Incarnation = "0123456789abcdef0123456789abcdef"
	if err := zapgate.WriteGate(s.Control, g); err != nil {
		t.Fatal(err)
	}
}

func closeGate(t *testing.T, s Slot, reason string) zapgate.Gate {
	t.Helper()
	g, _, err := zapgate.Status(s.Root)
	if err != nil {
		t.Fatal(err)
	}
	g.State, g.Reason, g.Generation = zapgate.StateClosed, reason, g.Generation+1
	if err := zapgate.WriteGate(s.Control, g); err != nil {
		t.Fatal(err)
	}
	return g
}

// Regression: agent-message-queue-xn04. After slot remove, slot add refused the
// queue with each control folder, so a removed slot could not come back.
func TestSlotRemoveThenAdd(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *Slot)
		want   string // Empty: the queue registers again.
	}{
		{name: "same queue", change: func(t *testing.T, s *Slot) { s.Workspace = tempDir(t) }},
		// A reboot changed the device number of the volume. The new slot record
		// then differed from the binding, and recovery refused the queue.
		{name: "renumbered volume", change: func(t *testing.T, s *Slot) {
			m, _, err := zapgate.LoadMarker(s.Root)
			if err != nil {
				t.Fatal(err)
			}
			token := strings.Split(m.RootToken, ":")
			token[2] += "7"
			m.RootToken = strings.Join(token, ":")
			if err := os.WriteFile(zapgate.BindingPath(s.Root), mustJSON(t, m), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		// Review of agent-message-queue-b250: slot add accepted another peer after a
		// reclaim, and the next push to it made the history unreadable.
		{name: "other peer", change: func(_ *testing.T, s *Slot) { s.PeerHostID = "hostc" }, want: "run amq-zap slot add project-a --root '"},
		{name: "other control", change: func(t *testing.T, s *Slot) { s.Control = tempDir(t) }, want: "run amq-zap slot add project-a --root '"},
		{name: "other name", change: func(_ *testing.T, s *Slot) { s.Env = "project-b" }, want: "run amq-zap slot add project-a --root '"},
		// Review of agent-message-queue-ikhd: the refusal called the queue folder
		// a copy and told the user to delete its only binding file.
		{name: "other spelling of the root", change: func(t *testing.T, s *Slot) {
			upper := filepath.Join(filepath.Dir(s.Root), "ROOT")
			if _, err := os.Stat(upper); err != nil {
				t.Skip("this file system does not ignore case")
			}
			s.Root = upper
		}, want: "/root', not '"},
		// Another name was no step here: the binding of this queue keeps its name.
		{name: "name taken", change: func(t *testing.T, s *Slot) {
			other := newSlot(t)
			if err := Add(other); err != nil {
				t.Fatal(err)
			}
		}, want: "; to free it, run amq-zap slot remove project-a; then run amq-zap slot add project-a --root '"},
		{name: "lost control", change: func(t *testing.T, s *Slot) {
			if err := os.RemoveAll(s.Control); err != nil {
				t.Fatal(err)
			}
		}, want: "is missing); put it back from a copy made after the last transfer or recovery, then run amq-zap slot add project-a --root '"},
		// The refusal was a raw gate error, or a command that ended in it.
		{name: "control reused", change: func(t *testing.T, s *Slot) {
			if err := os.RemoveAll(s.Control); err != nil {
				t.Fatal(err)
			}
			other := newSlot(t)
			other.Env, other.Control = "project-b", s.Control
			if err := Add(other); err != nil {
				t.Fatal(err)
			}
		}, want: "to register this queue, run amq-zap slot remove project-b, move the control folder '"},
		// The refusal did not name the folder to put back.
		{name: "lost workspace", change: func(t *testing.T, s *Slot) {
			if err := Add(*s); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(s.Workspace); err != nil {
				t.Fatal(err)
			}
			s.Workspace = tempDir(t)
		}, want: "/workspace' is missing); put that folder back, then run amq-zap slot add"},
		// Regressions from the review of PR 2943 (agent-message-queue-0tcw). The
		// refusal told the user to put back what is missing, and nothing was.
		{name: "unfinished recovery", change: interruptReclaim,
			want: "the recovery of this queue did not finish; run amq-zap reclaim --root '"},
		// The refusal said that the folder has the gate of another queue.
		{name: "unfinished recovery, lost workspace", change: func(t *testing.T, s *Slot) {
			interruptReclaim(t, s)
			if err := os.RemoveAll(s.Workspace); err != nil {
				t.Fatal(err)
			}
			s.Workspace = tempDir(t)
		}, want: "its slot cannot be loaded (SLOT_INVALID: the workspace '"},
		// The refusal said that the record does not match this queue.
		{name: "interrupted, lost workspace", change: func(t *testing.T, s *Slot) {
			if err := Add(*s); err != nil {
				t.Fatal(err)
			}
			if err := removeIndex(s.Env); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(s.Workspace); err != nil {
				t.Fatal(err)
			}
			s.Workspace = tempDir(t)
		}, want: "/workspace' is missing); correct that or move the record away, then run slot add again"},
		// The refusal told the user to delete the binding.
		{name: "renamed queue", change: func(t *testing.T, s *Slot) {
			if err := Add(*s); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(s.Root, s.Root+"-new"); err != nil {
				t.Fatal(err)
			}
			s.Root += "-new"
		}, want: "/root'; move it back to that path, then run slot add again"},
		{name: "other queue", change: func(t *testing.T, s *Slot) {
			other := newSlot(t)
			s.Root, s.RootIdentity = other.Root, other.RootIdentity
		}, want: "already has a gate that this queue is not bound to; choose a new folder for --control"},
		{name: "paused", change: func(t *testing.T, s *Slot) {
			if err := zapgate.Pause(s.Root); err != nil {
				t.Fatal(err)
			}
		}, want: "run amq-zap resume --root '"},
		// Resume refuses each of these gates, so its command alone was no step.
		{name: "offline copy", change: func(t *testing.T, s *Slot) {
			g := closeGate(t, *s, zapgate.ReasonStaged)
			stage := zapgate.Stage{Env: g.Env, Incarnation: g.Incarnation, Digest: strings.Repeat("a", 64), State: zapgate.Complete}
			for name, data := range map[string][]byte{"offline.json": mustJSON(t, stage), zapgate.StageFile: nil} {
				if err := os.WriteFile(filepath.Join(s.Control, name), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}, want: "--digest " + strings.Repeat("a", 64) + "; then run amq-zap resume --root '"},
		{name: "transfer fence", change: func(t *testing.T, s *Slot) {
			closeGate(t, *s, zapgate.ReasonTransferFence)
		}, want: "put the record back from a copy, then run slot add again"},
		{name: "surrendered", change: func(t *testing.T, s *Slot) {
			closeGate(t, *s, zapgate.ReasonSurrendered)
		}, want: "put the record back from a copy, then run slot add again"},
		{name: "recovery", change: func(t *testing.T, s *Slot) {
			closeGate(t, *s, zapgate.ReasonRecovery)
		}, want: "put the record back from a copy, then run slot add again"},
		{name: "damaged record", change: func(t *testing.T, s *Slot) {
			if err := os.WriteFile(filepath.Join(s.Control, SlotFilename), []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}
		}, want: "move the record away, then run slot add again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			s := newSlot(t)
			if err := Add(s); err != nil {
				t.Fatal(err)
			}
			s = reclaimed(t, s)
			if err := Remove(s.Env); err != nil {
				t.Fatal(err)
			}
			observe := func() zaptx.Observation {
				g, m, err := zapgate.Status(s.Root)
				if err != nil {
					t.Fatal(err)
				}
				o, err := zaptx.Observe(m, g)
				if err != nil {
					t.Fatal(err)
				}
				return o
			}
			again := s
			again.Incarnation, again.Created = strings.Repeat("f", 32), s.Created.Add(time.Hour)
			before := observe()
			tc.change(t, &again)
			err := Add(again)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("add = %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			m, _, err := zapgate.LoadMarker(s.Root)
			if err != nil {
				t.Fatal(err)
			}
			again.Incarnation, again.RootIdentity = s.Incarnation, m.RootToken
			if got, err := Load(s.Env); err != nil || got != again {
				t.Fatalf("slot = %+v, %v; want %+v", got, err, again)
			}
			if after := observe(); before.Epoch != 1 || !reflect.DeepEqual(after, before) {
				t.Fatalf("history = %+v, want %+v", after, before)
			}
		})
	}
}

// Regression from the review of agent-message-queue-xn04: the refusal of a
// session folder printed the queue path without quotes and without the name.
func TestSlotAddOnSessionPrintsUsableCommand(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newSlot(t)
	root := filepath.Join(filepath.Dir(s.Root), "bob's queue")
	session := filepath.Join(root, "collab")
	for _, dir := range []string{filepath.Join(root, "meta"), filepath.Join(root, "agents"), filepath.Join(session, "agents")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	s.Root = session
	err := Add(s)
	want := "; run amq-zap slot add project-a --root " + hookfile.ShellQuote(root) + " --workspace " + hookfile.ShellQuote(s.Workspace) +
		" --control " + hookfile.ShellQuote(s.Control) + " --peer hosta"
	if !errors.Is(err, zapgate.ErrNotFamilyBase) || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("add on a session = %v, want %q", err, want)
	}
}

func TestSlotRemoveRetainsReplacementIndex(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newSlot(t)
	if err := Add(s); err != nil {
		t.Fatal(err)
	}
	controlLock, err := os.OpenFile(filepath.Join(s.Control, zapgate.ControlLockName), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = controlLock.Close() }()
	if err := lock.Lock(controlLock); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Remove(s.Env) }()
	// A restored index is not the record Remove originally loaded.
	index, err := slotIndex(s.Env)
	if err != nil {
		t.Fatal(err)
	}
	replacement := newSlot(t)
	if err := os.WriteFile(index, mustJSON(t, indexEntry{Version: 1, Env: s.Env, Control: replacement.Control}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := lock.Unlock(controlLock); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("stale removal deleted a replacement index")
	}
	entry, err := readIndex(s.Env)
	if err != nil || entry.Control != replacement.Control {
		t.Fatalf("replacement index = %+v, %v", entry, err)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// refuseAdd fails, and does not wait, when the registration waits.
func refuseAdd(t *testing.T, s Slot, want string) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- Add(s) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("add with control %s = %v, want %q", s.Control, err, want)
		}
	case <-time.After(3 * time.Second):
		t.Errorf("add with control %s does not end", s.Control)
	}
}

// refuseLoad checks the refusal of the two commands that load a slot.
func refuseLoad(t *testing.T, s Slot, want string) {
	t.Helper()
	_, listErr := List()
	for _, err := range []error{listErr, Remove(s.Env)} {
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("refusal = %v, want %q", err, want)
		}
	}
}

func TestSlotRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, Slot)
	}{
		{name: "moved root", prepare: func(t *testing.T, s Slot) {
			if err := os.Rename(s.Root, s.Root+"-moved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(s.Root, 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(s.Env); !errors.Is(err, ErrMoved) {
				t.Fatalf("load: %v, want %v", err, ErrMoved)
			}
		}},
		{name: "closed gate", prepare: func(t *testing.T, s Slot) {
			if err := zapgate.Pause(s.Root); err != nil {
				t.Fatal(err)
			}
			if err := Remove(s.Env); err == nil {
				t.Fatal("closed-gate remove succeeded")
			}
		}},
		// Regressions from the review of PR 2943 (agent-message-queue-0tcw). Both
		// commands printed a raw file error.
		{name: "lost control", prepare: func(t *testing.T, s Slot) {
			if err := os.Rename(s.Control, s.Control+"-moved"); err != nil {
				t.Fatal(err)
			}
			refuseLoad(t, s, "SLOT_INVALID: the control folder "+hookfile.ShellQuote(s.Control)+" is missing; to load the slot project-a, put it back from a copy")
		}},
		// Regressions from the review of this refusal. The control folder is good
		// here, but the step replaced it with an older copy.
		{name: "lost binding", prepare: func(t *testing.T, s Slot) {
			if err := os.Remove(zapgate.BindingPath(s.Root)); err != nil {
				t.Fatal(err)
			}
			refuseLoad(t, s, "SLOT_INVALID: the binding file "+hookfile.ShellQuote(zapgate.BindingPath(s.Root))+" is missing; to load the slot project-a, put it back from a copy")
		}},
		{name: "unreadable gate", prepare: func(t *testing.T, s Slot) {
			gate := filepath.Join(s.Control, zapgate.GateName)
			if err := os.Remove(gate); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(gate, 0700); err != nil {
				t.Fatal(err)
			}
			refuseLoad(t, s, "zapgate: read gate: read "+gate+": is a directory; to load the slot project-a, correct that, then")
		}},
		// The refusal said that the folder is missing.
		{name: "control is a link", prepare: func(t *testing.T, s Slot) {
			if err := os.Rename(s.Control, s.Control+"-moved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(s.Control+"-moved", s.Control); err != nil {
				t.Fatal(err)
			}
			refuseLoad(t, s, "SLOT_INVALID: the path of the control folder "+hookfile.ShellQuote(s.Control)+" goes through a link to "+hookfile.ShellQuote(s.Control+"-moved")+"; to load the slot project-a, put the folder itself at that path")
		}},
		// The refusal said that the slot record is missing.
		{name: "control of a removed slot", prepare: func(t *testing.T, s Slot) {
			if err := os.Rename(s.Control, s.Control+"-moved"); err != nil {
				t.Fatal(err)
			}
			other := newSlot(t)
			other.Env, other.Control = "project-b", s.Control
			if err := Add(other); err != nil {
				t.Fatal(err)
			}
			if err := Remove(other.Env); err != nil {
				t.Fatal(err)
			}
			refuseLoad(t, s, "SLOT_INVALID: the control folder "+hookfile.ShellQuote(s.Control)+" now holds the gate of another queue with the name project-b; to load the slot project-a, move the control folder")
		}},
		// Both commands waited for the lock without end, and the list refused a
		// slot whose recovery became complete during the command.
		{name: "running recovery", prepare: func(t *testing.T, s Slot) {
			recovered := reclaimed(t, s)
			if err := Remove(s.Env); err != nil {
				t.Fatal(err)
			}
			good, err := os.ReadFile(filepath.Join(s.Control, zapgate.GateName))
			if err != nil {
				t.Fatal(err)
			}
			interruptReclaim(t, &recovered)
			release, ok, err := lock.TryExclusive(filepath.Join(s.Control, zapgate.ControlLockName))
			if err != nil || !ok {
				t.Fatalf("control lock = %t, %v", ok, err)
			}
			refuseLoad(t, s, "SLOT_INVALID: another command uses the control folder "+hookfile.ShellQuote(s.Control)+"; to load the slot project-a, wait until that command ends")
			done := make(chan error, 1)
			go func() {
				_, err := List()
				done <- err
			}()
			time.Sleep(100 * time.Millisecond) // The list waits for the lock now.
			if err := os.WriteFile(filepath.Join(s.Control, zapgate.GateName), good, 0600); err != nil {
				t.Fatal(err)
			}
			release()
			if err := <-done; err != nil {
				t.Fatalf("list after the recovery = %v", err)
			}
		}},
		// The registration waited for its own lock, or gave a queue that can
		// never move.
		{name: "control in queue", prepare: func(t *testing.T, _ Slot) {
			// A registration that waits keeps its locks, so no path shares one.
			for env, control := range map[string]string{"through-link": "link/control", "direct": "root/control", "around": "."} {
				s := newSlot(t)
				s.Env, s.Control = env, filepath.Join(filepath.Dir(s.Root), control)
				for _, dir := range []string{"agents", "meta"} {
					if err := os.Mkdir(filepath.Join(s.Root, dir), 0700); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(s.Root, "meta", "config.json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(s.Root, filepath.Join(filepath.Dir(s.Root), "link")); err != nil {
					t.Fatal(err)
				}
				refuseAdd(t, s, "cannot be inside one another; choose a folder outside the queue for --control")
				if entries, err := os.ReadDir(s.Root); err != nil || len(entries) != 2 {
					t.Errorf("queue = %v, %v; want agents and meta", entries, err)
				}
				if locks, err := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".amq", "zap", "slots", "."+env+"*")); err != nil || len(locks) != 0 {
					t.Errorf("locks = %v, %v", locks, err)
				}
			}
		}},
		// The refusals were "not a directory" without a path and "file exists".
		{name: "control is no folder", prepare: func(t *testing.T, _ Slot) {
			s := newSlot(t)
			s.Env = "project-b"
			dir := filepath.Dir(s.Root)
			file, link := filepath.Join(dir, "file"), filepath.Join(dir, "link")
			if err := os.WriteFile(file, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(dir, "missing"), link); err != nil {
				t.Fatal(err)
			}
			s.Control = filepath.Join(file, "control")
			refuseAdd(t, s, hookfile.ShellQuote(file)+" is not a folder; choose another path for --control")
			s.Control = link
			refuseAdd(t, s, hookfile.ShellQuote(link)+" is a link to a missing folder; choose another path for --control")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			s := newSlot(t)
			if err := Add(s); err != nil {
				t.Fatal(err)
			}
			tc.prepare(t, s)
		})
	}
}
