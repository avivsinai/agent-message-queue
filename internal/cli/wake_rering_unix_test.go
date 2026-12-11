//go:build darwin || linux

package cli

import (
	"reflect"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

func TestWakePiNoBridgeDisableAfterReRingDoesNotRestoreCohort(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.cfg.harness = harness.Pi
	h.cfg.injectMode = wakeInjectModePaste
	h.cfg.retryUntil = wakeRetryUntilDrained
	h.useSettingsFile(`{"schema":1,"settings":{"defer_while_input":false}}`)
	if !h.cfg.reloadSettings() {
		t.Fatal("initial settings not applied")
	}
	h.send("first", format.PriorityNormal)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("initial writes = %d, want 1", got)
	}
	var rings []time.Duration
	for elapsed := 10 * time.Second; elapsed <= 15*time.Minute; elapsed += 10 * time.Second {
		if elapsed == 4*time.Minute {
			h.useSettingsFile(`{"schema":1,"settings":{"defer_while_input":false,"re_ring_after":"0s"}}`)
		}
		h.advance(10 * time.Second)
		if elapsed == 4*time.Minute {
			runSettingsTicks(t, h, 1)
		} else {
			h.scan(h.cfg)
		}
		if h.rings() > 0 {
			rings = append(rings, elapsed)
		}
	}
	want := []time.Duration{3 * time.Minute}
	if !reflect.DeepEqual(rings, want) {
		t.Fatalf("write times after the first = %v, want %v", rings, want)
	}
}

func TestWakePiNoBridgeReRingEditDoesNotDelayDialogAddition(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.cfg.harness = harness.Pi
	h.cfg.injectMode = wakeInjectModePaste
	h.cfg.retryUntil = wakeRetryUntilDrained
	h.useSettingsFile(`{"schema":1,"settings":{"re_ring_after":"3m","defer_while_input":false}}`)
	if !h.cfg.reloadSettings() {
		t.Fatal("initial re-ring setting was not applied")
	}
	open := false
	h.cfg.dialogSource = func(time.Time) (wakeDialogState, error) {
		if open {
			return wakeDialogOpen, nil
		}
		return wakeDialogClosed, nil
	}
	h.send("first", format.PriorityNormal)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("initial writes = %d, want 1", got)
	}
	h.advance(time.Minute)
	open = true
	h.send("addition", format.PriorityUrgent)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("urgent addition typed while its dialog was open: %d", got)
	}
	h.advance(5 * time.Second)
	h.useSettingsFile(`{"schema":1,"settings":{"re_ring_after":"10m","defer_while_input":false}}`)
	runSettingsTicks(t, h, 1)
	h.advance(5 * time.Second)
	open = false
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("dialog-close addition writes after extending the re-ring = %d, want 1", got)
	}
}

func TestWakePiNoBridgeUrgentAdditionParksCombinedCohortAfterEdit(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.cfg.harness = harness.Pi
	h.cfg.injectMode = wakeInjectModePaste
	h.cfg.retryUntil = wakeRetryUntilDrained
	h.useSettingsFile(`{"schema":1,"settings":{"re_ring_after":"3m","defer_while_input":false}}`)
	if !h.cfg.reloadSettings() {
		t.Fatal("initial re-ring setting was not applied")
	}
	h.send("first", format.PriorityNormal)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("initial writes = %d, want 1", got)
	}
	h.advance(time.Minute)
	h.send("second", format.PriorityUrgent)
	h.useSettingsFile(`{"schema":1,"settings":{"re_ring_after":"10m","defer_while_input":false}}`)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("urgent addition writes after the live edit = %d, want 1", got)
	}
	if len(h.cfg.doorbell.cohort) != 2 || h.cfg.doorbell.cohort["first.md"] == nil || h.cfg.doorbell.cohort["second.md"] == nil {
		t.Fatalf("combined cohort = %+v, want first.md and second.md", h.cfg.doorbell.cohort)
	}
	if h.cfg.doorbell.phase != wakeDoorbellParked || h.cfg.doorbell.reRingPending() {
		t.Fatalf("combined cohort did not park without a pending re-ring: %+v", h.cfg.doorbell)
	}
	h.advance(10 * time.Minute)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("parked combined cohort wrote again = %d, want 0", got)
	}
}

func TestWakePiNoBridgeReRingDelayHotReloads(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.cfg.harness = harness.Pi
	h.cfg.injectMode = wakeInjectModePaste
	h.cfg.retryUntil = wakeRetryUntilDrained
	h.useSettingsFile(`{"schema":1,"settings":{"re_ring_after":"10m","defer_while_input":false}}`)
	if !h.cfg.reloadSettings() {
		t.Fatal("initial re-ring setting was not applied")
	}
	start := h.now
	h.send("first", format.PriorityNormal)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("initial doorbells = %d, want 1", got)
	}
	h.useSettingsFile(`{"schema":1,"settings":{"re_ring_after":"1m","defer_while_input":false}}`)
	cfg := runSettingsTicks(t, h, 1)
	if got, want := cfg.doorbell.nextAttempt, start.Add(time.Minute); !got.Equal(want) {
		t.Fatalf("retimed deadline = %v, want %v", got, want)
	}
	h.advance(time.Minute - time.Second)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("doorbells before the new delay = %d, want 0", got)
	}
	h.advance(time.Second)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("doorbells after the new delay = %d, want 1", got)
	}
}

func TestWakePiNoBridgeReRingDisableWhileWaiting(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.cfg.harness = harness.Pi
	h.cfg.injectMode = wakeInjectModePaste
	h.cfg.retryUntil = wakeRetryUntilDrained
	h.cfg.settings = defaultWakeSettings()
	h.send("first", format.PriorityNormal)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("initial doorbells = %d, want 1", got)
	}
	h.useSettingsFile(`{"schema":1,"settings":{"re_ring_after":"0s","defer_while_input":false}}`)
	runSettingsTicks(t, h, 1)
	h.advance(3 * time.Minute)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("doorbells after disabling the pending re-ring = %d, want 0", got)
	}
}

func TestWakePiNoBridgeReRingEditAfterHeldAddition(t *testing.T) {
	for _, test := range []struct {
		name   string
		after  string
		target time.Duration
	}{
		{name: "disable while waiting", after: "0s", target: 10*time.Minute + 20*time.Second},
		{name: "extend while waiting", after: "10m", target: 10 * time.Minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newWakeHoldHarness(t, wakeHoldPolicy{normal: 10 * time.Minute})
			h.cfg.harness = harness.Pi
			h.cfg.injectMode = wakeInjectModePaste
			h.cfg.retryUntil = wakeRetryUntilDrained
			h.useSettingsFile(`{"schema":1,"settings":{"hold_normal":"10m","defer_while_input":false}}`)
			if !h.cfg.reloadSettings() {
				t.Fatal("initial hold settings were not applied")
			}
			h.send("first", format.PriorityUrgent)
			h.scan(h.cfg)
			if got := h.rings(); got != 1 {
				t.Fatalf("initial urgent doorbells = %d, want 1", got)
			}
			h.advance(20 * time.Second)
			h.send("second", format.PriorityNormal)
			h.scan(h.cfg)
			if got := h.rings(); got != 0 {
				t.Fatalf("held addition rang early: %d", got)
			}
			h.advance(30 * time.Second)
			h.useSettingsFile(`{"schema":1,"settings":{"hold_normal":"10m","re_ring_after":"` + test.after + `","defer_while_input":false}}`)
			runSettingsTicks(t, h, 1)
			h.advance(test.target - 50*time.Second - time.Second)
			h.scan(h.cfg)
			if got := h.rings(); got != 0 {
				t.Fatalf("doorbells before %v = %d, want 0", test.target, got)
			}
			h.advance(time.Second)
			h.scan(h.cfg)
			if got := h.rings(); got != 1 {
				t.Fatalf("doorbells at %v = %d, want 1", test.target, got)
			}
		})
	}
}
