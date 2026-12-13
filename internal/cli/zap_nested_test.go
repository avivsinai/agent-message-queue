//go:build darwin || linux

package cli

import (
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Review found dispatch next acquired admission again for its notification.
func TestDispatchNextKeepsAdmissionThroughClaim(t *testing.T) {
	root := pullTestQueue(t)
	c := t.TempDir()
	if err := zapgate.SlotAdd(root, c, "e", "i"); err != nil {
		t.Fatal(err)
	}
	cards := pullTestCards{{ID: "work-123", Title: "Parser", Description: "Build the parser.", Status: "open", Labels: []string{"fleet"}}}
	paused := make(chan error, 1)
	started := false
	run := func(argv []string) ([]byte, error) {
		if !started {
			started = true
			go func() { paused <- zapgate.Pause(root) }()
			waitForZapCondition(t, func() bool { g, err := zapgate.ReadGate(c); return err == nil && g.State == zapgate.StateClosing })
		}
		return cards.run(argv)
	}
	result := dispatchResult(t, root, run, "next", "--me", "seat")
	if result.Opener == "" || !started {
		t.Fatal("claim not delivered")
	}
	if err := <-paused; err != nil {
		t.Fatal(err)
	}
}

// Review found launch close skipped the normal launch gate.
func TestLaunchCloseRefusesPausedSlot(t *testing.T) {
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
	err := runLaunch([]string{"close", "--root", root})
	if err == nil || !strings.Contains(err.Error(), "ZAP_GATE_CLOSED") || backend.closed != 0 {
		t.Fatalf("close=%d err=%v", backend.closed, err)
	}
}
