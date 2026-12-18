package cli

import (
	"testing"
	"time"
)

// R2 hunt on 2026-12-17, after #2621: a hook-doorbell seat with a newer owner
// draft polled on input_stale_for instead of the write guard's five-minute
// release. A settings reload must still recheck promptly without releasing
// the reminder early.
func TestHookReminderUsesFiveMinuteStaleDeadline(t *testing.T) {
	lastRead := time.Unix(1_800_000_000, 0)
	cfg := &wakeConfig{
		publishedChannel: wakeChannelHook,
		settings:         defaultWakeSettings(),
		inputGuard:       &wakeInputGuard{lastOwnRead: lastRead},
	}
	cfg.settings.inputGuard = true
	cfg.settings.inputStaleFor = time.Second
	wait, held := cfg.reminderHold(lastRead.Add(time.Minute))
	if !held || wait != wakeDoorbellRetryBase {
		t.Fatalf("reminder hold = %v (held %t), want a %v settings recheck before the five-minute release", wait, held, wakeDoorbellRetryBase)
	}
	if wait, held = cfg.reminderHold(lastRead.Add(5 * time.Minute)); held || wait != 0 {
		t.Fatalf("reminder hold at release = %v (held %t), want released", wait, held)
	}
}
