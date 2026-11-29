//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// The held-hook handoff must survive a hook that reserved its output and
// then disappeared before the harness could start the drain turn.
func TestUndrainedHeldHookIsNotTypedAfterTheHoldEnds(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	const session = "c5c1e868-a911-476c-85f2-b7c9caa692a8"
	cfg := h.cfg
	cfg.terminalGeneration = "held-hook-generation"
	owner, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	setLiveTestWake(t, h, cfg.terminalGeneration)
	dir, err := openExistingWakeAgentDir(h.root, cfg.me)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	cfg.recordSettingsApplied = func(status wakeSettingsAppliedStatus) error {
		return recordWakeSettingsApplied(dir, inspectWakeTerminalGeneration(h.root, cfg.me), status, 0)
	}
	h.send("request", "urgent")
	pending, err := coopStopPending(h.root, cfg.me)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %v, %v", pending, err)
	}
	mail := pending[0]
	marker := wakeDialogMarker{Schema: 1, Event: "PermissionRequest", Tool: "Bash", SessionID: session, Host: &owner}
	raw, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentBase(h.root, cfg.me), wakeDialogFileName), raw, 0600); err != nil {
		t.Fatal(err)
	}
	cause := wakeDialogHoldCause{session: session, host: &owner}
	if err := cfg.offerHeldHook(cause, map[string]os.FileInfo{mail.File.Name(): mail.File}); err != nil {
		t.Fatal(err)
	}
	w := observeSeatWake(h.root, cfg.me)
	// A terminal waiter armed before its owner revoked the opt-in has no
	// authority to take this offer. The main Stop still has its own channel.
	if got, err := claimHeldHook(h.root, cfg.me, w, session, owner, true, pending, []string{mail.ID}); err != nil || got {
		t.Fatalf("revoked waiter claimed mail: %v, %v", got, err)
	}
	for _, want := range []bool{true, false} {
		got, err := claimHeldHook(h.root, cfg.me, w, session, owner, false, pending, []string{mail.ID})
		if err != nil || got != want {
			t.Fatalf("reservation = %t, %v; want %t", got, err, want)
		}
	}
	if reason := heldHookUncertainty(h.root, cfg.me); !strings.Contains(reason, "may have announced") {
		t.Fatalf("uncertain outcome = %q", reason)
	}
	if err := cfg.finishHeldHook(); err != nil {
		t.Fatal(err)
	}
	if got, err := claimHeldHook(h.root, cfg.me, w, session, owner, false, pending, []string{mail.ID}); err != nil || got {
		t.Fatalf("withdrawn offer accepted: %v, %v", got, err)
	}
	if left := withoutSubmittedHeldMail(h.root, cfg.me, pending); len(left) != 0 {
		t.Fatalf("possibly submitted file remained eligible for another hook: %v", left)
	}
	h.scan(cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed after reservation: %v", h.injected)
	}
	if err := os.Remove(filepath.Join(fsq.AgentInboxNew(h.root, cfg.me), mail.File.Name())); err != nil {
		t.Fatal(err)
	}
	h.send("request", "urgent")
	h.scan(cfg)
	if len(h.injected) == 0 {
		t.Fatal("replacement inbox file did not get its own notification")
	}
}

// In the terminal proof, an already running waiter wrote its ordinary ring
// before seeing the held offer. The owner saw "no waiter" despite unread mail.
func TestHeldPrimaryReportsItsUndrainedRing(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.send("primary", "urgent")
	pending, err := coopStopPending(h.root, h.cfg.me)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %v, %v", pending, err)
	}
	mail := pending[0]
	// A real announcement follows the inbox file's arrival.
	when := time.Now().Add(-time.Second)
	path := filepath.Join(fsq.AgentInboxNew(h.root, h.cfg.me), mail.File.Name())
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	id, ok := captureWakeFileIdentity(info)
	if !ok {
		t.Fatal("no inbox identity")
	}
	dir := fsq.AgentBase(h.root, h.cfg.me)
	r := heldHookRecord{Schema: 1, Generation: "primary", Session: "main", PrimaryInFlight: true, Offer: map[string]wakeFileIdentity{info.Name(): id}}
	if err := writeCoopHookState(filepath.Join(dir, heldHookFile), r); err != nil {
		t.Fatal(err)
	}
	if err := writeCoopHookState(filepath.Join(dir, coopWaitStateFile), coopWaitState{Schema: 1, ClaudeSession: "main", RangIDs: []string{mail.ID}}); err != nil {
		t.Fatal(err)
	}
	if text := heldHookUncertainty(h.root, h.cfg.me); !strings.Contains(text, "may have announced") {
		t.Fatalf("undrained ring was silent: %q", text)
	}
}
