package cli

import (
	"testing"
	"time"
)

// Without a hook, reminderHold measures from the wake's own read. A later
// owner read must not postpone that deadline.
func TestReminderHoldUsesOwnReadWithoutHook(t *testing.T) {
	ownRead := time.Unix(1_800_000_000, 0)
	for _, tc := range []struct {
		name     string
		elapsed  time.Duration
		wantWait time.Duration
		wantHeld bool
	}{
		{name: "before the own read release", elapsed: 29 * time.Second, wantWait: time.Second, wantHeld: true},
		{name: "at the own read release", elapsed: 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			samples := 0
			cfg := &wakeConfig{
				injectMode: wakeInjectModeRaw,
				settings:   defaultWakeSettings(),
				inputGuard: &wakeInputGuard{
					lastOwnRead: ownRead,
					sample: func() (ttyInputState, error) {
						samples++
						return ttyInputState{hasLastRead: true, lastRead: ownRead.Add(29 * time.Second)}, nil
					},
				},
			}
			cfg.settings.inputGuard = true
			cfg.settings.inputStaleFor = 30 * time.Second
			wait, held := cfg.reminderHold(ownRead.Add(tc.elapsed))
			if held != tc.wantHeld || wait != tc.wantWait || samples != 0 {
				t.Fatalf("reminder hold = %v (held %t), samples %d; want %v (held %t), no owner sample", wait, held, samples, tc.wantWait, tc.wantHeld)
			}
		})
	}
}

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
