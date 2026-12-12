//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Review found an inner send could release admission before the next settlement.
func TestPauseWaitsForThreeSettlements(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root, items := buildSettleFixture(t)
	old := time.Now().Add(-48 * time.Hour)
	for i, name := range []string{"second", "third"} {
		op := items[0]
		op.id = settleTestID(old, i+6, "pid5_x")
		writeSettleTestOpener(t, root, op, name)
	}
	control := t.TempDir()
	if err := zapgate.SlotAdd(root, control, "e", "i"); err != nil {
		t.Fatal(err)
	}
	inbox := fsq.AgentInboxNew(root, "beta")
	before := countDir(t, inbox)
	settled, paused := make(chan error, 1), make(chan error, 1)
	// Presence refresh follows delivery and precedes the next group.
	err := lock.WithExclusiveFileLock(filepath.Join(fsq.AgentBase(root, "alpha"), presence.LockName), func() error {
		go func() {
			settled <- runThread([]string{"settle", "--root", root, "--me", "alpha", "--older-than", "24h"})
		}()
		waitForZapCondition(t, func() bool { return countDir(t, inbox) == before+1 })
		go func() { paused <- zapgate.Pause(root) }()
		waitForZapCondition(t, func() bool { g, err := zapgate.ReadGate(control); return err == nil && g.State == zapgate.StateClosing })
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-settled; err != nil {
		t.Fatal(err)
	}
	if err := <-paused; err != nil {
		t.Fatal(err)
	}
	if got := countDir(t, inbox) - before; got != 3 {
		t.Fatalf("settled %d groups", got)
	}
}

func waitForZapCondition(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for queue transition")
		}
		time.Sleep(time.Millisecond)
	}
}

// Review found cross-project replies did not cover the routed root.
func TestReplyAdmitsBothProjects(t *testing.T) {
	clearSendMailboxTestEnv(t)
	left, right := t.TempDir(), t.TempDir()
	setup := func(dir, name, peer, other string) string {
		base := filepath.Join(dir, ".agent-mail")
		root := filepath.Join(base, "collab")
		if err := runInit([]string{"--root", base, "--agents", "alice,bob"}); err != nil {
			t.Fatal(err)
		}
		if err := runInit([]string{"--root", root, "--agents", "alice,bob"}); err != nil {
			t.Fatal(err)
		}
		rc := "{\"root\":\".agent-mail\",\"project\":\"" + name + "\",\"peers\":{\"" + peer + "\":\"" + filepath.Join(other, ".agent-mail") + "\"}}"
		if err := os.WriteFile(filepath.Join(dir, ".amqrc"), []byte(rc), 0600); err != nil {
			t.Fatal(err)
		}
		if err := zapgate.SlotAdd(base, t.TempDir(), "e", "i"); err != nil {
			t.Fatal(err)
		}
		return root
	}
	src := setup(left, "left", "right", right)
	dst := setup(right, "right", "left", left)
	t.Chdir(t.TempDir())
	resetAmqrcCache()
	defer resetAmqrcCache()
	if err := runSend([]string{"--root", src, "--me", "alice", "--to", "bob", "--project", "right", "--body", "question"}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(fsq.AgentInboxNew(dst, "bob"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("request: %v %v", entries, err)
	}
	args := []string{"--root", dst, "--me", "bob", "--id", strings.TrimSuffix(entries[0].Name(), ".md"), "--body", "answer"}
	if err := zapgate.Pause(src); err != nil {
		t.Fatal(err)
	}
	if err := runReply(args); err == nil || !strings.Contains(err.Error(), "ZAP_GATE_CLOSED") {
		t.Fatalf("paused reply: %v", err)
	}
	if countDir(t, fsq.AgentInboxNew(src, "alice")) != 0 || countDir(t, fsq.AgentOutboxSent(dst, "bob")) != 0 {
		t.Fatal("paused reply wrote mail")
	}
	if err := zapgate.Resume(src); err != nil {
		t.Fatal(err)
	}
	if err := runReply(args); err != nil {
		t.Fatal(err)
	}
	if countDir(t, fsq.AgentInboxNew(src, "alice")) != 1 {
		t.Fatal("reply missing")
	}
}

func TestClosingGateDrainsExistingWriters(t *testing.T) {
	root, control := probeZapRoot(t)
	var owners []*zapgate.Handle
	for range 8 {
		h, err := zapgate.Admit(root)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Release()
		owners = append(owners, h)
	}
	done := make(chan error, 1)
	go func() { done <- zapgate.Pause(root) }()
	waitForZapCondition(t, func() bool { g, err := zapgate.ReadGate(control); return err == nil && g.State == zapgate.StateClosing })
	if h, err := zapgate.Admit(root); err == nil {
		h.Release()
		t.Fatal("new admission while closing")
	} else if !strings.Contains(err.Error(), "ZAP_GATE_CLOSED") {
		t.Fatal(err)
	}
	for i, h := range owners {
		select {
		case err := <-done:
			t.Fatalf("pause returned with %d writers: %v", len(owners)-i, err)
		default:
		}
		h.Release()
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
