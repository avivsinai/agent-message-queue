//go:build darwin || linux

package main

import (
	"bytes"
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
		"alpha/agents/bob/inbox/new/one.md":          mail("one"),
		"agents/bob/inbox/cur/two.md":                mail("two"),
		"agents/bob/receipts/two__bob__drained.json": encoded(t, receipt.New("two", "work/test", "alice", "bob", "drained", "")),
	}
	s, _ := fencedSlot(t, func(root string) {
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
	evidence, err := zapslot.InspectReclaim("demo")
	mustOK(t, err)
	after, err := zapslot.Reclaim("demo", evidence, strings.Repeat("f", 32), time.Now().UTC(), time.Now().UTC())
	mustOK(t, err)
	var digest string
	mustOK(t, zapslot.Reconcile("demo", func(b, c *fsq.DeliveryRoot, m zapgate.Marker, tx string) (bool, error) {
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
		if code := run([]string{"reconcile", "demo", "--" + action, digest}); code != 0 {
			t.Fatalf("%s exit %d", action, code)
		}
		select {
		case text := <-prompt:
			if action == "discharge" && (!strings.Contains(text, `mailbox="bob" id="one" subject="Check result"`) || !strings.Contains(text, "amq send --root ")) {
				t.Fatalf("missing outcome before confirmation: %q", text)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("missing confirmation prompt")
		}

	}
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
		})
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
		h, err := zapgate.Admit(s.Root + "/alpha")
		mustOK(t, err)
		defer h.Release()
		for _, dir := range []string{"alpha/agents/bob/inbox/new", "agents/bob/inbox/cur", "agents/bob/receipts", "alpha/agents/bob/receipts"} {
			files, err := os.ReadDir(filepath.Join(s.Root, dir))
			mustOK(t, err)
			if len(files) != 0 {
				t.Errorf("%s has %v", dir, files)
			}
		}
	})
}

// Review reproduced a crash between publishing a journal and unlinking its temporary name.
func TestRecoveryFinishesInterruptedPublication(t *testing.T) {
	dir := t.TempDir()
	id, err := fsq.SnapshotDeliveryRoot(dir)
	mustOK(t, err)
	c, err := fsq.OpenDeliveryRoot(dir, id)
	mustOK(t, err)
	defer func() { _ = c.Close() }()
	data := []byte("record")
	mustOK(t, os.WriteFile(filepath.Join(dir, "record"), data, 0400))
	tmp := filepath.Join(dir, ".record.tmp-1")
	mustOK(t, os.Link(filepath.Join(dir, "record"), tmp))
	ok, err := recoveryFile(c, "record", data, false)
	mustOK(t, err)
	if _, err := os.Lstat(tmp); !ok || !os.IsNotExist(err) {
		t.Fatalf("incomplete recovery: %v %v", ok, err)
	}
}
