//go:build darwin || linux

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/notificationattempt"
)

func holdWaiterForTest(t *testing.T, root, me string) func() {
	t.Helper()
	release, held, err := lock.TryExclusive(filepath.Join(fsq.AgentBase(root, me), coopWaitLockFile))
	if err != nil || !held {
		t.Fatalf("take waiter lock: held=%t, err=%v", held, err)
	}
	return release
}

// The wake yields only when the hook covers every message of the cohort:
// a waiter holds the lock and no hook announced it, or a hook announced it
// less than hookRingGrace ago. Rows 2 and 4 to 6 come from review findings
// H9 and H14: an announced message that nobody drained left the waiter
// silent on it and the wake yielding to that waiter, so it was never
// announced again (a Stop-guard report and an inbox file not named
// <id>.md escaped the first fix). Rows 9 and 10 come from finding H17: mail
// that arrived in the turn a ring started, when no waiter runs, was typed
// into that running turn. Row 11 comes from H18: the wake yielded for an
// inbox file with no readable header, which the waiter cannot ring.
func TestHookDoorbellYieldsOnlyToCurrentDeliveryEvidence(t *testing.T) {
	type record struct {
		ids []string
		age time.Duration
	}
	type mail struct{ file, id string }
	one := []mail{{"mail.md", "mail"}}
	for _, tc := range []struct {
		name      string
		published wakeChannel
		locked    bool
		rang      *record
		blocked   *record
		inbox     []mail
		yield     bool
		owner     time.Duration // the age of the owner file; zero: no owner file
	}{
		{"1 waiter, mail not announced", wakeChannelHook, true, nil, nil, one, true, 0},
		{"2 waiter, mail rung 3 minutes ago", wakeChannelHook, true, &record{[]string{"mail"}, 3 * time.Minute}, nil, one, false, 0},
		{"3 waiter, mail rung 30 s ago", wakeChannelHook, true, &record{[]string{"mail"}, 30 * time.Second}, nil, one, true, 0},
		{"4 waiter, mail reported by the Stop guard 3 minutes ago", wakeChannelHook, true, nil, &record{[]string{"mail"}, 3 * time.Minute}, one, false, 0},
		{"5 waiter, one message covered and one stale", wakeChannelHook, true,
			&record{[]string{"fresh"}, 30 * time.Second}, &record{[]string{"stale"}, 3 * time.Minute},
			[]mail{{"fresh.md", "fresh"}, {"stale.md", "stale"}}, false, 0},
		{"6 waiter, bridged file name rung 3 minutes ago", wakeChannelHook, true,
			&record{[]string{"mail"}, 3 * time.Minute}, nil, []mail{{"bridged-copy.md", "mail"}}, false, 0},
		{"7 no waiter, mail rung 30 s ago", wakeChannelHook, false, &record{[]string{"mail"}, 30 * time.Second}, nil, one, true, 0},
		{"8 no waiter, nothing announced", wakeChannelHook, false, nil, nil, one, false, 0},
		{"9 no waiter, another message rung 30 s ago", wakeChannelHook, false, &record{[]string{"other"}, 30 * time.Second}, nil, one, true, 0},
		{"10 no waiter, another message rung 3 minutes ago", wakeChannelHook, false, &record{[]string{"other"}, 3 * time.Minute}, nil, one, false, 0},
		// An empty id stands for a file with no readable header.
		{"11 waiter, an inbox file with no readable header", wakeChannelHook, true, nil, nil, []mail{{"broken.md", ""}}, false, 0},
		// Row 12 comes from finding H22, codex's live run T11 on 899a64b0:
		// the waiter wrote its rang record just after the wake's scan read
		// its clock, the negative age read as old, and the wake typed the
		// full doorbell 1.6 s after a fresh ring. Row 13 keeps the guard: a
		// time far ahead is not a fresh ring.
		{"12 no waiter, mail rung 50 ms after the scan's now", wakeChannelHook, false, &record{[]string{"mail"}, -50 * time.Millisecond}, nil, one, true, 0},
		{"13 no waiter, mail rung 1 hour after the scan's now", wakeChannelHook, false, &record{[]string{"mail"}, -time.Hour}, nil, one, false, 0},
		// Row 14 comes from the review of 889b523c: a turn end started a
		// waiter less than one debounce after mail arrived, the older waiter
		// left without a ring, and the wake scanned while no process held
		// the lock, so it typed for mail that the new waiter rang 1.1 s
		// later. The review of 912dcf71 added the bound: the wake held for
		// its whole retry time (5 s) after a waiter that died before it took
		// the lock, so the hold ends with the hand-over time.
		{"14 no lock holder, a waiter declared itself 300 ms ago", wakeChannelHook, false, nil, nil, one, true, 300 * time.Millisecond},
		{"unpublished", "", true, nil, nil, one, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWakeHoldHarness(t, wakeHoldPolicy{})
			h.cfg.publishedChannel = tc.published
			if tc.locked {
				defer holdWaiterForTest(t, h.root, "codex")()
			}
			agent := fsq.AgentBase(h.root, "codex")
			for path, rec := range map[string]*record{
				filepath.Join(agent, coopWaitStateFile): tc.rang,
				filepath.Join(agent, coopStopStateFile): tc.blocked,
			} {
				if rec == nil {
					continue
				}
				var state any = coopWaitState{Schema: 1, RangIDs: rec.ids}
				if filepath.Base(path) == coopStopStateFile {
					state = coopStopState{Schema: 1, BlockedIDs: rec.ids}
				}
				if err := writeCoopHookState(path, state); err != nil {
					t.Fatal(err)
				}
				at := h.now.Add(-rec.age)
				if err := os.Chtimes(path, at, at); err != nil {
					t.Fatal(err)
				}
			}
			if tc.owner != 0 {
				path := filepath.Join(agent, coopWaitOwnerFile)
				if err := writeCoopHookState(path, "newer-waiter"); err != nil {
					t.Fatal(err)
				}
				at := h.now.Add(-tc.owner)
				if err := os.Chtimes(path, at, at); err != nil {
					t.Fatal(err)
				}
			}
			for _, m := range tc.inbox {
				if m.id != "" {
					h.sendAs(m.file, m.id)
					continue
				}
				path, err := deliverToInboxForTest(t, h.root, "codex", m.file, []byte("not a message\n"))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, h.now, h.now); err != nil {
					t.Fatal(err)
				}
			}
			h.scan(h.cfg)
			want := 1
			if tc.yield {
				want = 0
			}
			if got := h.rings(); got != want {
				t.Fatalf("typed doorbells = %d, want %d", got, want)
			}
			if tc.owner != 0 {
				if wait, held := h.cfg.hookYield(h.now, []string{"mail"}); !held || wait > coopWaitHandOver-tc.owner {
					t.Fatalf("hold for a waiter that takes over = %v (held %t), want at most the rest of the hand-over time", wait, held)
				}
			}
		})
	}
}

func TestHookDoorbellYieldsToFreshCompaction(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.cfg.applyPublishedChannel(wakeChannelHook)
	agent := fsq.AgentBase(h.root, "codex")
	// Field order: ring 07:33:16; next mail 07:34:08; typing 07:35:16,
	// thirteen seconds before the harness finished compacting at 07:35:29.
	// PreCompact at 07:35:04 is 108 seconds before that record's grace ends.
	// No live waiter at the deadline matches the field: only the fresh
	// PreCompact record can then cover the newly arrived mail.
	h.advance(-3 * time.Minute)
	path := filepath.Join(agent, coopWaitStateFile)
	if err := writeCoopHookState(path, coopWaitState{Schema: 1, RangIDs: []string{"first-mail"}}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, h.now, h.now); err != nil {
		t.Fatal(err)
	}
	h.advance(52 * time.Second)
	h.send("new-mail", format.PriorityNormal)
	compaction := filepath.Join(agent, coopCompactionStateFile)
	if err := writeCoopHookState(compaction, coopCompactionState{Schema: 1, Session: "session-1", Source: "pre-compact"}); err != nil {
		t.Fatal(err)
	}
	preCompact := h.now.Add(56 * time.Second)
	if err := os.Chtimes(compaction, preCompact, preCompact); err != nil {
		t.Fatal(err)
	}
	h.advance(time.Minute + 8*time.Second)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("typed doorbells during compaction = %d, want 0", got)
	}
	wait, held := h.cfg.hookYield(h.now, []string{"new-mail"})
	if !held || wait != wakeDoorbellRetryBase {
		t.Fatalf("recheck = %v (held %t), want a %v recheck inside the 108s grace", wait, held, wakeDoorbellRetryBase)
	}
	if reason := h.cfg.hookYieldReason; reason != "the harness compacts its context; its compact hook announces the mail" {
		t.Fatalf("reason = %q", reason)
	}
	h.advance(121 * time.Second) // Both compaction and old-ring grace ended.
	if wait, held := h.cfg.hookYield(h.now, []string{"new-mail"}); held {
		t.Fatalf("the wake still yields for %v after both graces ended", wait)
	}

	// Review regression: a fresh PreCompact cannot retain an already
	// announced but never drained mail past that announcement's deadline.
	h = newWakeHoldHarness(t, wakeHoldPolicy{})
	h.cfg.applyPublishedChannel(wakeChannelHook)
	agent = fsq.AgentBase(h.root, "codex")
	h.send("new-mail", format.PriorityNormal)
	h.advance(-(hookRingGrace + time.Second))
	stop := filepath.Join(agent, coopStopStateFile)
	if err := writeCoopHookState(stop, coopStopState{Schema: 1, BlockedIDs: []string{"new-mail"}}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(stop, h.now, h.now); err != nil {
		t.Fatal(err)
	}
	if err := writeCoopHookState(filepath.Join(agent, coopCompactionStateFile), coopCompactionState{Schema: 1, Session: "session-1", Source: "pre-compact"}); err != nil {
		t.Fatal(err)
	}
	h.advance(hookRingGrace + time.Second)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("doorbells after an expired announced mail and fresh PreCompact = %d, want 1", got)
	}
}

func TestHookDoorbellResumesTypingWhenTheWaiterEnds(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.cfg.settings.hookDoorbell = true
	h.cfg.recordSettingsApplied = func(wakeSettingsAppliedStatus) error { return errors.New("write failed") }
	noteWakeSettingsApplied(h.cfg, wakeSettingsAppliedStatus{})
	release := holdWaiterForTest(t, h.root, "codex")
	if _, held := h.cfg.hookYield(h.now, nil); held {
		release()
		t.Fatal("yielded before the channel was published")
	}
	h.cfg.recordSettingsApplied = func(wakeSettingsAppliedStatus) error { return nil }
	if err := retryPendingWakeSettingsApplied(h.cfg); err != nil {
		release()
		t.Fatal(err)
	}
	h.send("a", format.PriorityNormal)
	h.scan(h.cfg)
	release()
	if len(h.injected) != 0 {
		t.Fatalf("terminal writes while held: %q", h.injected)
	}
	if attempts, err := notificationattempt.List(h.root, "codex", ""); err != nil || len(attempts) != 0 {
		t.Fatalf("ledger while held: %v, %v", attempts, err)
	}
	h.advance(hookRingGrace)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("doorbells after release = %d, want 1", got)
	}
}
