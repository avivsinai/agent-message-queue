package cli

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

type reviewOutstandingNative struct{ calls int }

func (n *reviewOutstandingNative) Notify(map[string]os.FileInfo, time.Time, func() error) (bool, error) {
	n.calls++
	return true, nil
}
func (n *reviewOutstandingNative) Observe() (bool, error) { return false, nil }
func (n *reviewOutstandingNative) Close() error           { return nil }

func TestReviewNativeOutstandingKeepsExistingAdditionRevival(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	native := &reviewOutstandingNative{}
	h.cfg.native = native
	h.cfg.injectMode = wakeInjectModeClaudeNative
	h.send("opening", format.PriorityNormal)
	h.scan(h.cfg)
	for i := range 4 {
		h.send(fmt.Sprintf("urgent-%d", i), format.PriorityUrgent)
		h.scan(h.cfg)
	}
	if native.calls != 5 || h.cfg.doorbell.phase != wakeDoorbellParked || h.cfg.doorbell.reminderAttempts != 0 || h.cfg.doorbell.attemptsBeforeParked != 0 {
		t.Fatalf("setup native calls=%d phase=%v reminders=%d anchor=%d", native.calls, h.cfg.doorbell.phase, h.cfg.doorbell.reminderAttempts, h.cfg.doorbell.attemptsBeforeParked)
	}
	h.advance(wakeDoorbellRetryMax + time.Second)
	h.send("normal", format.PriorityNormal)
	h.scan(h.cfg)
	if native.calls != 6 {
		t.Fatalf("ordinary addition failed to revive native: calls=%d budget=%d", native.calls, h.cfg.doorbell.attemptBudget)
	}
}
