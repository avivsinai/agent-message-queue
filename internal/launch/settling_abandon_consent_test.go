//go:build darwin || linux

package launch

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Regression (#2796 amit11 second review): a crash that leaves an ordinary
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
		if plain.ExitCode != 6 || plain.Reason != "seat_rollback_conflict" {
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
		if plain.ExitCode != 6 || plain.Reason != "seat_rollback_conflict" {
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
		if plain.ExitCode != 6 || plain.Reason != "seat_rollback_conflict" {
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
}
