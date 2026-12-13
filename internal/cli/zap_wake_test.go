//go:build darwin || linux

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Review found wake could create a mailbox during pause. Local presence can still refresh.
func TestWakeQueuePause(t *testing.T) {
	for _, op := range []string{"presence", "mailbox"} {
		t.Run(op, func(t *testing.T) {
			root, _ := probeZapRoot(t)
			me := "bob"
			if op == "mailbox" {
				me = "carol"
				if err := os.Mkdir(filepath.Join(root, "agents", me), 0700); err != nil {
					t.Fatal(err)
				}
			}
			agent, err := openExistingWakeAgentDir(root, me)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = agent.Close() }()
			if err := zapgate.Pause(root); err != nil {
				t.Fatal(err)
			}
			if op == "presence" {
				if err := touchWakePresenceInDir(agent, me); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(agent.path, "presence.json")); err != nil {
					t.Fatal(err)
				}
				return
			}
			before := snapshotTreeDigest(t, root)
			err = ensureWakeMailbox(agent)
			if err == nil || !strings.Contains(err.Error(), "ZAP_GATE_CLOSED") || before != snapshotTreeDigest(t, root) {
				t.Fatalf("paused wake changed the queue or returned the wrong refusal: %v", err)
			}
			if err := zapgate.Resume(root); err != nil {
				t.Fatal(err)
			}
			if err := ensureWakeMailbox(agent); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(agent.path, "inbox/new")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Review found both seat operations could reach backend changes without admission.
func TestSeatChangesRefusePause(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, _, _ := setupCloseStopSession(t, "collab", "claude", backend)
	base, familyErr := zapgate.FamilyBase(root)
	if familyErr != nil {
		t.Fatal(familyErr)
	}
	if err := zapgate.SlotAdd(base, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	before := snapshotTreeDigest(t, root)
	for _, op := range []string{"replace", "remove"} {
		err := runLaunch([]string{"seat", op, "--root", root, "--handle", "claude", "--stop"})
		if err == nil || !strings.Contains(err.Error(), "ZAP_GATE_CLOSED") || backend.closed != 0 || before != snapshotTreeDigest(t, root) {
			t.Errorf("%s closed=%d err=%v", op, backend.closed, err)
		}
	}
}

// Review found startup and re-exec exited on a paused slot.
func TestPausedWakeStartup(t *testing.T) {
	root, _ := probeZapRoot(t)
	agent, err := openExistingWakeAgentDir(root, "bob")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agent.Close() }()
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	disabled := true
	start := wakeStart{flags: &wakeStartFlags{noSelfUpgrade: &disabled}, me: "bob", root: root, activeAgentDir: agent}
	if err := start.prepareNotifier(); err != nil {
		t.Fatal(err)
	}
}
