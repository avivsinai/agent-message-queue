//go:build darwin || linux

package launch

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Regression: a crash that leaves an ordinary
// settling_absent journal, followed by a spawn_failed ticket, must let a rerun
// with --abandon-failed retire the failed evidence. The request consent is
// recorded into the journal under the lease before the post-lease recheck; the
// plain rerun still refuses and preserves ticket, binding, and conversation.
func TestSettlingAbsentReplayRecordsAbandonConsent(t *testing.T) {
	t.Run("rex", func(t *testing.T) {
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.base.wrapper = func(_, _ string) {}
		crashMutated := f.replace
		crashMutated.CrashHook = func(stage string) error {
			if stage == "seat_rex_mutated" {
				return errors.New("crash at mutated")
			}
			return nil
		}
		if res := ReplaceSeat(crashMutated); res.Reason != "crash_injected" {
			t.Fatalf("setup = %+v", res)
		}
		j, err := LoadJournal(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		tab := f.base.fake.launched()
		target := "block:" + strings.TrimPrefix(j.SeatOp.NewResource, rexBlockPrefix)
		tab.Panes = slices.DeleteFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == target })

		// Plain settling pass writes an ordinary (non-Abandon) settling journal.
		settlingReq := f.replace
		settlingReq.CrashHook = func(stage string) error {
			if stage == "seat_rex_settling_written" {
				return errors.New("crash after settling journal")
			}
			return nil
		}
		if res := ReplaceSeat(settlingReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("settling setup = %+v", res)
		}
		j, err = LoadJournal(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		if j.SeatOp.Phase != SeatOpPhaseSettlingAbsent || j.SeatOp.abandonConsented() {
			t.Fatalf("journal = %+v", j.SeatOp)
		}
		failProviderExecForTest(t, f.replace.Root, "coder", j.SeatOp.SeatNonce)

		beforeBinding, err := LoadBinding(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		beforeConversation, err := LoadConversation(f.replace.Root, "coder")
		if err != nil {
			t.Fatal(err)
		}

		// Plain rerun refuses and preserves everything.
		plain := ReplaceSeat(f.replace)
		if plain.ExitCode != 6 || plain.Reason != "seat_replace_unfinished" {
			t.Fatalf("plain settling rerun = %+v", plain)
		}
		after, loadErr := LoadExecutionTicket(f.replace.Root, "coder")
		if loadErr != nil || !FailedSeatTicketAbandonable(after, j.SeatOp.SeatNonce) {
			t.Fatalf("failed evidence after plain rerun = %+v, %v", after, loadErr)
		}
		afterBinding, _ := LoadBinding(f.replace.Root)
		afterConversation, _ := LoadConversation(f.replace.Root, "coder")
		if !reflect.DeepEqual(beforeBinding, afterBinding) || !reflect.DeepEqual(beforeConversation, afterConversation) {
			t.Fatalf("plain rerun mutated binding or conversation")
		}

		// The abandon dry-run must report would_abandon_failed, matching the
		// real abandon run (the request consent must reach the dry-run branch).
		dryAbandon := f.replace
		dryAbandon.DryRun = true
		dryAbandon.AbandonFailed = true
		if got := ReplaceSeat(dryAbandon); got.ExitCode != 0 || got.Outcome != "would_abandon_failed" {
			t.Fatalf("dry-run abandon = %+v, want would_abandon_failed", got)
		}

		// Abandon rerun retires the failed ticket, keeps binding and conversation.
		abandon := f.replace
		abandon.AbandonFailed = true
		if got := ReplaceSeat(abandon); got.ExitCode != 0 || got.Outcome != "abandoned_failed" {
			rem := ""
			if got.Remedy != nil {
				rem = *got.Remedy
			}
			t.Fatalf("explicit abandonment after retained failure = exit=%d reason=%s remedy=%q", got.ExitCode, got.Reason, rem)
		}
		if _, err := LoadExecutionTicket(f.replace.Root, "coder"); err == nil {
			t.Fatal("explicit abandonment retained failed ticket")
		}
		if conv, err := LoadConversation(f.replace.Root, "coder"); err != nil || !reflect.DeepEqual(conv, f.priorConv) {
			t.Fatalf("prior conversation not preserved: %+v err=%v", conv, err)
		}
	})

	t.Run("rex_pending_spawn_failed", func(t *testing.T) {
		// A capture provider that is not pre-spawn leaves a pending/spawn_failed
		// ticket via prepare's failExecutionArgv. Both reruns must recover it.
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.base.wrapper = func(_, _ string) {}
		crashMutated := f.replace
		crashMutated.CrashHook = func(stage string) error {
			if stage == "seat_rex_mutated" {
				return errors.New("crash at mutated")
			}
			return nil
		}
		if res := ReplaceSeat(crashMutated); res.Reason != "crash_injected" {
			t.Fatalf("setup = %+v", res)
		}
		j, err := LoadJournal(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		tab := f.base.fake.launched()
		target := "block:" + strings.TrimPrefix(j.SeatOp.NewResource, rexBlockPrefix)
		tab.Panes = slices.DeleteFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == target })

		settlingReq := f.replace
		settlingReq.CrashHook = func(stage string) error {
			if stage == "seat_rex_settling_written" {
				return errors.New("crash after settling journal")
			}
			return nil
		}
		if res := ReplaceSeat(settlingReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("settling setup = %+v", res)
		}
		j, err = LoadJournal(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		if j.SeatOp.Phase != SeatOpPhaseSettlingAbsent || j.SeatOp.abandonConsented() {
			t.Fatalf("journal = %+v", j.SeatOp)
		}
		recordPendingSpawnFailedTicket(t, f.replace.Root, "coder", j.SeatOp.SeatNonce)

		// The failed evidence still needs explicit consent: the plain rerun refuses.
		plain := ReplaceSeat(f.replace)
		if plain.ExitCode != 6 || plain.Reason != "seat_replace_unfinished" {
			t.Fatalf("plain rerun with pending/spawn_failed = %+v", plain)
		}
		// The abandon rerun recovers the pending/spawn_failed ticket.
		abandon := f.replace
		abandon.AbandonFailed = true
		if got := ReplaceSeat(abandon); got.ExitCode != 0 || got.Outcome != "abandoned_failed" {
			rem := ""
			if got.Remedy != nil {
				rem = *got.Remedy
			}
			t.Fatalf("abandon rerun with pending/spawn_failed = exit=%d reason=%s remedy=%q", got.ExitCode, got.Reason, rem)
		}
		if _, err := LoadExecutionTicket(f.replace.Root, "coder"); err == nil {
			t.Fatal("pending/spawn_failed ticket was not retired")
		}
	})

	t.Run("cmux", func(t *testing.T) {
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		crashMutated := f.replace
		crashMutated.CrashHook = func(stage string) error {
			if stage == "seat_cmux_mutated" {
				return errors.New("crash at mutated")
			}
			return nil
		}
		if res := ReplaceSeat(crashMutated); res.Reason != "crash_injected" {
			t.Fatalf("setup = %+v", res)
		}
		j, err := LoadJournal(f.root)
		if err != nil {
			t.Fatal(err)
		}
		newID, _ := parseCmuxSurfaceResource(j.SeatOp.NewResource)
		f.srv.closeSurface(newID)

		settlingReq := f.replace
		settlingReq.CrashHook = func(stage string) error {
			if stage == "seat_cmux_settling_written" {
				return errors.New("crash after settling journal")
			}
			return nil
		}
		if res := ReplaceSeat(settlingReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("settling setup = %+v", res)
		}
		j, err = LoadJournal(f.root)
		if err != nil {
			t.Fatal(err)
		}
		if j.SeatOp.Phase != SeatOpPhaseSettlingAbsent || j.SeatOp.abandonConsented() {
			t.Fatalf("journal = %+v", j.SeatOp)
		}
		failProviderExecForTest(t, f.root, "coder", j.SeatOp.SeatNonce)

		beforeBinding, err := LoadBinding(f.root)
		if err != nil {
			t.Fatal(err)
		}
		beforeConversation, err := LoadConversation(f.root, "coder")
		if err != nil {
			t.Fatal(err)
		}
		plain := ReplaceSeat(f.replace)
		if plain.ExitCode != 6 || plain.Reason != "seat_replace_unfinished" {
			t.Fatalf("plain settling rerun = %+v", plain)
		}
		after, loadErr := LoadExecutionTicket(f.root, "coder")
		if loadErr != nil || !FailedSeatTicketAbandonable(after, j.SeatOp.SeatNonce) {
			t.Fatalf("failed evidence after plain rerun = %+v, %v", after, loadErr)
		}
		afterBinding, _ := LoadBinding(f.root)
		afterConversation, _ := LoadConversation(f.root, "coder")
		if !reflect.DeepEqual(beforeBinding, afterBinding) || !reflect.DeepEqual(beforeConversation, afterConversation) {
			t.Fatalf("plain rerun mutated binding or conversation")
		}
		abandon := f.replace
		abandon.AbandonFailed = true
		if got := ReplaceSeat(abandon); got.ExitCode != 0 || got.Outcome != "abandoned_failed" {
			rem := ""
			if got.Remedy != nil {
				rem = *got.Remedy
			}
			t.Fatalf("explicit abandonment after retained failure = exit=%d reason=%s remedy=%q", got.ExitCode, got.Reason, rem)
		}
		if _, err := LoadExecutionTicket(f.root, "coder"); err == nil {
			t.Fatal("explicit abandonment retained failed ticket")
		}
		if conv, err := LoadConversation(f.root, "coder"); err != nil || !reflect.DeepEqual(conv, f.priorConv) {
			t.Fatalf("prior conversation not preserved: %+v err=%v", conv, err)
		}
	})

	t.Run("ghostty", func(t *testing.T) {
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", true)
		crashMutated := f.replace
		crashMutated.CrashHook = func(stage string) error {
			if stage == "seat_ghostty_mutated" {
				return errors.New("crash at mutated")
			}
			return nil
		}
		if res := ReplaceSeat(crashMutated); res.Reason != "crash_injected" {
			t.Fatalf("setup = %+v", res)
		}
		j, err := LoadJournal(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		newID, _ := parseGhosttyTerminalResource(j.SeatOp.NewResource)
		if _, err := f.base.fake.run(f.replace.Context, "close-terminal", newID); err != nil {
			t.Fatal(err)
		}

		settlingReq := f.replace
		settlingReq.CrashHook = func(stage string) error {
			if stage == "seat_ghostty_settling_written" {
				return errors.New("crash after settling journal")
			}
			return nil
		}
		if res := ReplaceSeat(settlingReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("settling setup = %+v", res)
		}
		j, err = LoadJournal(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		if j.SeatOp.Phase != SeatOpPhaseSettlingAbsent || j.SeatOp.abandonConsented() {
			t.Fatalf("journal = %+v", j.SeatOp)
		}
		failProviderExecForTest(t, f.replace.Root, "coder", j.SeatOp.SeatNonce)
		editGhosttyTicket(t, f.replace.Root, "coder", func(ticket *ExecutionTicket) {
			if ticket.GhosttySeat != nil && ticket.GhosttySeat.Holder != nil {
				ticket.GhosttySeat.Holder.ProcessStart = "other-seat-start"
			}
		})

		beforeBinding, err := LoadBinding(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		beforeConversation, err := LoadConversation(f.replace.Root, "coder")
		if err != nil {
			t.Fatal(err)
		}
		plain := ReplaceSeat(f.replace)
		if plain.ExitCode != 6 || plain.Reason != "seat_replace_unfinished" {
			t.Fatalf("plain settling rerun = %+v", plain)
		}
		after, loadErr := LoadExecutionTicket(f.replace.Root, "coder")
		if loadErr != nil || !FailedSeatTicketAbandonable(after, j.SeatOp.SeatNonce) {
			t.Fatalf("failed evidence after plain rerun = %+v, %v", after, loadErr)
		}
		afterBinding, _ := LoadBinding(f.replace.Root)
		afterConversation, _ := LoadConversation(f.replace.Root, "coder")
		if !reflect.DeepEqual(beforeBinding, afterBinding) || !reflect.DeepEqual(beforeConversation, afterConversation) {
			t.Fatalf("plain rerun mutated binding or conversation")
		}
		abandon := f.replace
		abandon.AbandonFailed = true
		if got := ReplaceSeat(abandon); got.ExitCode != 0 || got.Outcome != "abandoned_failed" {
			rem := ""
			if got.Remedy != nil {
				rem = *got.Remedy
			}
			t.Fatalf("explicit abandonment after retained failure = exit=%d reason=%s remedy=%q", got.ExitCode, got.Reason, rem)
		}
		if _, err := LoadExecutionTicket(f.replace.Root, "coder"); err == nil {
			t.Fatal("explicit abandonment retained failed ticket")
		}
		if conv, err := LoadConversation(f.replace.Root, "coder"); err != nil || !reflect.DeepEqual(conv, f.priorConv) {
			t.Fatalf("prior conversation not preserved: %+v err=%v", conv, err)
		}
	})
	t.Run("consent_outlives_interrupted_abandon", func(t *testing.T) {
		// An abandon run records consent under the lease, then is interrupted
		// before the ticket unlink. The next plain rerun must finish the abandon.
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.base.wrapper = func(_, _ string) {}
		crashMutated := f.replace
		crashMutated.CrashHook = func(stage string) error {
			if stage == "seat_rex_mutated" {
				return errors.New("crash at mutated")
			}
			return nil
		}
		if res := ReplaceSeat(crashMutated); res.Reason != "crash_injected" {
			t.Fatalf("setup = %+v", res)
		}
		j, err := LoadJournal(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		tab := f.base.fake.launched()
		target := "block:" + strings.TrimPrefix(j.SeatOp.NewResource, rexBlockPrefix)
		tab.Panes = slices.DeleteFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == target })

		settlingReq := f.replace
		settlingReq.CrashHook = func(stage string) error {
			if stage == "seat_rex_settling_written" {
				return errors.New("crash after settling journal")
			}
			return nil
		}
		if res := ReplaceSeat(settlingReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("settling setup = %+v", res)
		}
		j, err = LoadJournal(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		failProviderExecForTest(t, f.replace.Root, "coder", j.SeatOp.SeatNonce)

		// The abandon run writes consent, then crashes before the unlink.
		abandonCrash := f.replace
		abandonCrash.AbandonFailed = true
		abandonCrash.CrashHook = func(stage string) error {
			if stage == "seat_settling_conv_restored" {
				return errors.New("crash after consent write")
			}
			return nil
		}
		if res := ReplaceSeat(abandonCrash); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("interrupted abandon = %+v", res)
		}
		j, err = LoadJournal(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		if !j.SeatOp.abandonConsented() {
			t.Fatalf("consent was not persisted after interruption: %+v", j.SeatOp)
		}

		// The plain rerun (no --abandon-failed) finishes the abandon.
		if got := ReplaceSeat(f.replace); got.ExitCode != 0 || got.Outcome != "abandoned_failed" {
			rem := ""
			if got.Remedy != nil {
				rem = *got.Remedy
			}
			t.Fatalf("plain rerun after interrupted abandon = exit=%d reason=%s remedy=%q", got.ExitCode, got.Reason, rem)
		}
		if _, err := LoadExecutionTicket(f.replace.Root, "coder"); err == nil {
			t.Fatal("failed ticket survived consent-outlives rerun")
		}
	})

	t.Run("tmux", func(t *testing.T) {
		f := newPathBSeatFixture(t, false)
		f.onNewWindow = func(pane, _, _ string) {
			f.mu.Lock()
			delete(f.panes, pane)
			f.mu.Unlock()
		}
		// Initial replacement observes the vanished pane and exits unconfirmed.
		if res := ReplaceSeat(f.req); res.ExitCode != 6 {
			t.Fatalf("initial replacement = %+v", res)
		}
		// A plain rerun writes an ordinary (non-Abandon) settling journal, then
		// crashes before applying the settling steps.
		crash := f.req
		crash.CrashHook = func(stage string) error {
			if stage == "seat_settling_journal_written" {
				return errors.New("crash after ordinary settling journal")
			}
			return nil
		}
		if res := ReplaceSeat(crash); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("settling crash = %+v", res)
		}
		j, err := LoadJournal(f.req.Root)
		if err != nil {
			t.Fatal(err)
		}
		if j.SeatOp.Phase != SeatOpPhaseSettlingAbsent || j.SeatOp.abandonConsented() {
			t.Fatalf("journal = %+v", j.SeatOp)
		}
		failProviderExecForTest(t, f.req.Root, "coder", j.SeatOp.SeatNonce)

		// Plain rerun refuses with the actionable abandon remedy.
		plain := ReplaceSeat(f.req)
		if plain.ExitCode != 6 || plain.Reason != "seat_replace_unfinished" {
			t.Fatalf("plain settling rerun = %+v", plain)
		}

		// Abandon dry-run reports would_abandon_failed.
		dry := f.req
		dry.DryRun = true
		dry.AbandonFailed = true
		if got := ReplaceSeat(dry); got.ExitCode != 0 || got.Outcome != "would_abandon_failed" {
			t.Fatalf("tmux abandon dry-run = %+v, want would_abandon_failed", got)
		}

		// Abandon rerun records consent and retires the failed ticket.
		abandon := f.req
		abandon.AbandonFailed = true
		if got := ReplaceSeat(abandon); got.ExitCode != 0 || got.Outcome != "abandoned_failed" {
			rem := ""
			if got.Remedy != nil {
				rem = *got.Remedy
			}
			t.Fatalf("tmux abandon rerun = exit=%d reason=%s remedy=%q", got.ExitCode, got.Reason, rem)
		}
		if _, err := LoadExecutionTicket(f.req.Root, "coder"); err == nil {
			t.Fatal("tmux abandon retained failed ticket")
		}
	})

}

// recordPendingSpawnFailedTicket records a nonce-matched pending/spawn_failed
// ticket, the shape prepare's failExecutionArgv leaves for a capture provider
// that is not pre-spawn.
func recordPendingSpawnFailedTicket(t *testing.T, root *fsq.DeliveryRoot, handle, seatNonce string) {
	t.Helper()
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(root, seatNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	ticket.LaunchNonce = seatNonce
	ticket.State = ExecutionPending
	ticket.Reason = "spawn_failed"
	ticket.Execution = nil
	ticket.ProviderProcess = nil
	ticket.ExecutionProcess = nil
	if err := WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
}
