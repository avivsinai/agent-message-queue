//go:build darwin || linux

package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/receipt"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/creack/pty"
)

func TestReconcileReclaimedFamily(t *testing.T) {
	mail := func(id string) []byte {
		data, err := (format.Message{Header: format.Header{ID: id, From: "alice", To: []string{"bob"}, Thread: "work/test", Subject: "Check result"}, Body: "original"}).MarshalPreserveBody()
		mustOK(t, err)
		return data
	}
	want := map[string][]byte{
		"meta/config.json":                           []byte(`{"version":1,"created_utc":"2026-01-01T00:00:00Z","agents":["alice","bob"]}`),
		"meta/display-aliases.json":                  displayAliasBytes(),
		"alpha/agents/bob/inbox/new/one.md":          mail("one"),
		"agents/bob/inbox/cur/two.md":                mail("two"),
		"agents/bob/receipts/two__bob__drained.json": encoded(t, receipt.New("two", "work/test", "alice", "bob", "drained", "")),
	}
	s, tx := grantedSlot(t, true, func(root string) {
		for _, dir := range []string{root, root + "/alpha"} {
			mustOK(t, fsq.EnsureRootDirs(dir))
			for _, agent := range []string{"alice", "bob"} {
				mustOK(t, fsq.EnsureAgentDirs(dir, agent))
			}
		}
		for name, data := range want {
			put(t, root+"/"+name, data)
		}
	})
	confirmedReclaim(t, s, tx)
	after, err := zapslot.Load(s.Env)
	mustOK(t, err)
	digest, confirm := reconcilePrompts(t, s, true)
	t.Run("archive", func(t *testing.T) {
		confirm(t, "archive-all")
		name := filepath.Join(s.Control, "recovery-"+after.Incarnation+".tar")
		file, err := os.Open(name)
		mustOK(t, err)
		defer func() { _ = file.Close() }()
		_, got, err := zapstate.Read(file, func(e zapstate.Entry, data []byte) error {
			path := checkpointPath(e)
			if !bytes.Equal(data, want[path]) {
				t.Errorf("archive changed %s", path)
			}
			delete(want, path)
			return nil
		}, zapstate.Classify)
		mustOK(t, err)
		if got != digest || len(want) != 0 {
			t.Fatalf("digest %s missing %v", got, want)
		}
	})
	t.Run("closed until discharge", func(t *testing.T) {
		if h, err := zapgate.Admit(s.Root + "/alpha"); err == nil {
			h.Release()
			t.Fatal("archive reopened session")
		} else if !strings.Contains(err.Error(), "closed/recovery") {
			t.Fatal(err)
		}
	})
	t.Run("discharge", func(t *testing.T) {
		confirm(t, "discharge")
		g, _, err := zapgate.Status(s.Root)
		mustOK(t, err)
		if g.State != zapgate.StateOpen || g.Incarnation != after.Incarnation || g.Incarnation == s.Incarnation {
			t.Fatalf("discharged gate: %+v", g)
		}
		h, err := zapgate.Admit(s.Root + "/alpha")
		mustOK(t, err)
		defer h.Release()
		if _, err := os.Lstat(filepath.Join(s.Root, "meta", "display-aliases.json")); !os.IsNotExist(err) {
			t.Errorf("alias sidecar stayed on retired source: %v", err)
		}
		for _, dir := range []string{"alpha/agents/bob/inbox/new", "agents/bob/inbox/cur", "agents/bob/receipts", "alpha/agents/bob/receipts"} {
			files, err := os.ReadDir(filepath.Join(s.Root, dir))
			mustOK(t, err)
			if len(files) != 0 {
				t.Errorf("%s has %v", dir, files)
			}
		}
	})
	// Review found that the retired slot blocked settlement of the first replacement attempt.
	t.Run("settle replacement abort", func(t *testing.T) {
		h, err := zaptx.NextHistory(s.Root)
		mustOK(t, err)
		remote := strings.Repeat("6", 32)
		hello := zaptx.Hello{Proto: 1, Tx: strings.Repeat("5", 32), Env: s.Env, SrcSlot: after.Incarnation, DstSlot: remote, Role: zaptx.Destination, Epoch: h.Epoch + 1, Predecessor: h.GrantHash, Nonce: strings.Repeat("7", 32)}
		mustOK(t, zaptx.Start(s.Root, s.PeerHostID, hello, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
			return zaptx.Slot{Env: s.Env, Local: after.Incarnation, Remote: remote, Role: zaptx.Source, Peer: s.PeerHostID}, h, nil
		}))
		mustOK(t, zaptx.Append(s.Root, hello.Tx, zaptx.Record{Phase: "aborting"}))
		e, err := zaptx.InspectLocalAbort(s.Root, hello.Tx)
		mustOK(t, err)
		mustOK(t, zaptx.SettleLocalAbort(s.Root, e))
		got, err := zaptx.NextHistory(s.Root)
		mustOK(t, err)
		if got != h {
			t.Fatalf("abort changed lineage: %+v", got)
		}
	})
}

func reconcilePrompts(t *testing.T, s zapslot.Slot, checkMail bool) (string, func(*testing.T, string)) {
	t.Helper()
	var digest string
	mustOK(t, zapslot.Reconcile(s.Env, func(b, c *fsq.DeliveryRoot, m zapgate.Marker, tx string) (bool, error) {
		manifest, err := familyManifest(b, m, false)
		if err != nil {
			return false, err
		}
		digest, err = writeCheckpoint(io.Discard, b, manifest)
		return false, err
	}))
	confirm := func(t *testing.T, action string) {
		t.Helper()
		master, slave, err := pty.Open()
		mustOK(t, err)
		defer func() { _ = master.Close(); _ = slave.Close() }()
		in, out := os.Stdin, os.Stdout
		defer func() { os.Stdin, os.Stdout = in, out }()
		os.Stdin, os.Stdout = slave, slave
		prompt := make(chan string, 1)
		go func() {
			var output strings.Builder
			buf := make([]byte, 4096)
			for {
				n, err := master.Read(buf)
				output.Write(buf[:n])
				if err != nil || strings.Contains(output.String(), "to continue: ") {
					prompt <- output.String()
					return
				}
			}
		}()
		_, err = master.WriteString(action + " " + digest + "\n")
		mustOK(t, err)
		if code := run([]string{"reconcile", s.Env, "--" + action, digest}); code != 0 {
			t.Fatalf("%s exit %d", action, code)
		}
		select {
		case text := <-prompt:
			if checkMail && action == "discharge" && (!strings.Contains(text, `mailbox="bob" id="one" subject="Check result"`) || !strings.Contains(text, "amq send --root ")) {
				t.Fatalf("missing outcome before confirmation: %q", text)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("missing confirmation prompt")
		}

	}
	return digest, confirm
}

// Reclaim reset the epoch and refused the next push to a fresh peer slot.
// The real companion must accept the pinned predecessor and activate once.
func TestPushAfterReclaim(t *testing.T) {
	a, b := pushPair(t)
	put(t, filepath.Join(a.Root, "meta", "config.json"), []byte(`{"version":1,"created_utc":"2026-01-01T00:00:00Z","agents":["builder"]}`))
	tx := recordGrant(t, a, true)
	retired, err := zaptx.ReadSourceEvidence(a.Root, tx)
	mustOK(t, err)
	confirmedReclaim(t, a, tx)
	_, confirm := reconcilePrompts(t, a, false)
	confirm(t, "archive-all")
	confirm(t, "discharge")
	h, err := zaptx.NextHistory(a.Root)
	mustOK(t, err)
	if h.Epoch != retired.Grant.Epoch || h.GrantHash != retired.Grant.GrantHash {
		t.Fatalf("history after discharge: %+v, want prior grant %+v", h, retired.Grant)
	}
	waivers := map[zapstate.Handoff]bool{{Root: "base", Seat: "builder"}: true}
	// Review of agent-message-queue-b250: an older version registered another peer
	// here, and the push to it gave no reason and no step.
	record := filepath.Join(a.Control, zapslot.SlotFilename)
	registered, err := os.ReadFile(record)
	mustOK(t, err)
	wrong, err := zapslot.Load(a.Env)
	mustOK(t, err)
	wrong.PeerHostID = "hostc"
	mustOK(t, os.WriteFile(record, reclaimJSON(t, wrong), 0600))
	if _, err := pushTransfer(zapCommandContext(), a.Env, wrong.PeerHostID, waivers); !errors.Is(err, zaptx.ErrConflict) || !strings.Contains(err.Error(), "the queue moved with the host "+a.PeerHostID+", not hostc; run amq-zap slot remove ") || !strings.HasSuffix(err.Error(), " --peer "+a.PeerHostID) {
		t.Fatalf("push to another peer: %v", err)
	}
	mustOK(t, os.WriteFile(record, registered, 0600))
	v, err := pushTransfer(zapCommandContext(), a.Env, a.PeerHostID, waivers)
	mustOK(t, err)
	got, err := zaptx.Read(b.Root, v.Tx)
	mustOK(t, err)
	if got.Phase != "active" || got.Epoch != h.Epoch+1 || got.Gate != zapgate.StateOpen {
		t.Fatalf("new peer: %+v", got)
	}
}

// Review reproduced a crash between publishing a journal and unlinking its temporary name.
func TestRecoveryFinishesInterruptedPublication(t *testing.T) {
	for _, name := range []string{".record.tmp-1", ".record.tmp-1798117420615930000-96982-928cd35dbf13"} {
		dir := t.TempDir()
		id, err := fsq.SnapshotDeliveryRoot(dir)
		mustOK(t, err)
		c, err := fsq.OpenDeliveryRoot(dir, id)
		mustOK(t, err)
		defer func() { _ = c.Close() }()
		data := []byte("record")
		mustOK(t, os.WriteFile(filepath.Join(dir, "record"), data, 0400))
		tmp := filepath.Join(dir, name)
		mustOK(t, os.Link(filepath.Join(dir, "record"), tmp))
		ok, err := recoveryFile(c, "record", data, false)
		mustOK(t, err)
		if _, err := os.Lstat(tmp); !ok || !os.IsNotExist(err) {
			t.Fatalf("incomplete recovery of %s: %v %v", name, ok, err)
		}
	}
}
