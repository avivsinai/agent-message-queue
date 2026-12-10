package cli

// Purpose: guards hold-by-priority in the wake doorbell (--hold-normal,
// --hold-low). Each test drives notifyNewMessages with a fake clock and a fake
// terminal writer against a real inbox. They break if a normal burst rings
// more than once or later than first arrival + hold, if a drain does not
// cancel a held doorbell, if urgent mail waits behind a hold or a parked
// cohort, if a restart restarts the hold, or if zero holds change today's
// schedule.

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

type wakeHoldHarness struct {
	t        *testing.T
	root     string
	now      time.Time
	injected []string
	cfg      *wakeConfig
}

func newWakeHoldHarness(t *testing.T, policy wakeHoldPolicy) *wakeHoldHarness {
	t.Helper()
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	stubRawInputDrained(t, func(time.Duration, time.Duration) (time.Duration, bool, error) {
		return 0, true, nil
	})
	stubRawInjectSleep(t)
	h := &wakeHoldHarness{t: t, root: root, now: time.Unix(1_800_000_000, 0)}
	h.cfg = h.newConfig(policy)
	return h
}

// newConfig is a fresh waker on the same inbox: a restart.
func (h *wakeHoldHarness) newConfig(policy wakeHoldPolicy) *wakeConfig {
	return &wakeConfig{
		me:             "codex",
		root:           h.root,
		session:        "s",
		wakeOwner:      &wakeOwner{},
		injectMode:     wakeInjectModeRaw,
		settings:       wakeSettings{holdNormal: policy.normal, holdLow: policy.low},
		doorbellNow:    func() time.Time { return h.now },
		attentionIsTTY: func() bool { return false },
		terminalWrite: checkedTerminalWriter(func(text string) error {
			h.injected = append(h.injected, text)
			return nil
		}),
	}
}

// send delivers a message whose arrival (file mtime) is the fake now. An
// empty priority leaves the header without one.
func (h *wakeHoldHarness) send(name, priority string) {
	h.sendLabeled(name, priority, nil)
}

// sendLabeled delivers a message with explicit labels; an empty priority
// leaves the header without one.
func (h *wakeHoldHarness) sendLabeled(name, priority string, labels []string) {
	h.t.Helper()
	h.deliver(name+".md", name, priority, "", labels)
}

// sendAs delivers a normal message with header id id in the inbox file
// file, as a bridge or a DLQ retry can.
func (h *wakeHoldHarness) sendAs(file, id string) {
	h.t.Helper()
	h.deliver(file, id, format.PriorityNormal, "", nil)
}

func (h *wakeHoldHarness) deliver(file, id, priority, notify string, labels []string) {
	h.t.Helper()
	msg := format.Message{
		Header: format.Header{
			Schema: 1, ID: id, From: "peer", To: []string{"codex"},
			Thread: "p2p/codex__peer", Subject: id, Priority: priority, Notify: notify,
			Labels:  labels,
			Created: "2026-07-28T15:00:00Z",
		},
		Body: "body",
	}
	data, err := msg.Marshal()
	if err != nil {
		h.t.Fatal(err)
	}
	path, err := deliverToInboxForTest(h.t, h.root, "codex", file, data)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := os.Chtimes(path, h.now, h.now); err != nil {
		h.t.Fatal(err)
	}
}

func (h *wakeHoldHarness) scan(cfg *wakeConfig) {
	h.t.Helper()
	if err := notifyNewMessages(cfg); err != nil {
		h.t.Fatalf("notifyNewMessages: %v", err)
	}
}

// rings returns the doorbells typed since the last call.
func (h *wakeHoldHarness) rings() int {
	n := strings.Count(strings.Join(h.injected, "|"), coopWakeDoorbell)
	h.injected = nil
	return n
}

func (h *wakeHoldHarness) advance(d time.Duration) { h.now = h.now.Add(d) }

func (h *wakeHoldHarness) drain() {
	h.t.Helper()
	runDrainJSON(h.t, h.root, "codex", 100, false)
}

func (h *wakeHoldHarness) deadline() time.Time {
	h.t.Helper()
	deadline, ok := h.cfg.doorbell.nextDeadline()
	if !ok {
		h.t.Fatal("no doorbell deadline is set")
	}
	return deadline
}

var wakeHoldRecommended = wakeHoldPolicy{normal: 5 * time.Minute, low: 30 * time.Minute}

func TestWakePiNoBridgeReRingsUndrainedOnce(t *testing.T) {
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
	h.advance(3*time.Minute - time.Second)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("doorbells before the re-ring delay = %d, want 0", got)
	}
	h.advance(time.Second)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("doorbells after the re-ring delay = %d, want 1", got)
	}
	h.advance(3 * time.Minute)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("doorbells after the only re-ring = %d, want 0", got)
	}
}

func TestWakePiNoBridgeReRingDisabled(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.cfg.harness = harness.Pi
	h.cfg.injectMode = wakeInjectModePaste
	h.cfg.retryUntil = wakeRetryUntilDrained
	h.cfg.settings = defaultWakeSettings()
	h.cfg.settings.reRingAfter = 0
	h.send("first", format.PriorityNormal)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("initial doorbells = %d, want 1", got)
	}
	h.advance(3 * time.Minute)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("doorbells with re-ring disabled = %d, want 0", got)
	}
}

func TestWakePiNoBridgeAdditionAfterReRingDoesNotReRingAgain(t *testing.T) {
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
			h.send("addition", format.PriorityNormal)
		}
		h.advance(10 * time.Second)
		h.scan(h.cfg)
		if h.rings() > 0 {
			rings = append(rings, elapsed)
		}
	}
	want := []time.Duration{3 * time.Minute, 4 * time.Minute}
	if !reflect.DeepEqual(rings, want) {
		t.Fatalf("write times after the first = %v, want %v", rings, want)
	}
}

func TestWakePiNoBridgeDialogCloseKeepsAdditionDeadline(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.cfg.harness = harness.Pi
	h.cfg.injectMode = wakeInjectModePaste
	h.cfg.retryUntil = wakeRetryUntilDrained
	h.useSettingsFile(`{"schema":1,"settings":{"defer_while_input":false}}`)
	if !h.cfg.reloadSettings() {
		t.Fatal("initial settings not applied")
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
	var rings []time.Duration
	for elapsed := 10 * time.Second; elapsed <= 6*time.Minute; elapsed += 10 * time.Second {
		switch elapsed {
		case time.Minute:
			open = true
			h.send("addition", format.PriorityUrgent)
		case time.Minute + 10*time.Second:
			open = false
		}
		h.advance(10 * time.Second)
		h.scan(h.cfg)
		if h.rings() > 0 {
			rings = append(rings, elapsed)
		}
	}
	want := []time.Duration{time.Minute + 10*time.Second}
	if !reflect.DeepEqual(rings, want) {
		t.Fatalf("write times after the first = %v, want %v", rings, want)
	}
}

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

func TestWakePiNoBridgeRawEnterConfirmationSchedulesReRing(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.cfg.harness = harness.Pi
	h.cfg.injectMode = wakeInjectModeRaw
	h.cfg.retryUntil = wakeRetryUntilDrained
	h.cfg.settings = defaultWakeSettings()
	drained := false
	stubRawInputDrained(t, func(time.Duration, time.Duration) (time.Duration, bool, error) {
		return 0, drained, nil
	})
	h.send("first", format.PriorityNormal)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("initial raw doorbells = %d, want 1", got)
	}
	if !h.cfg.inputDelivery.pending() {
		t.Fatal("raw fixture confirmed its Enter before the rescue scan")
	}
	drained = true
	h.advance(wakeDoorbellRetryBase)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("rescue Enter repeated the doorbell text: %d", got)
	}
	if h.cfg.inputDelivery.pending() {
		t.Fatal("raw fixture did not confirm its rescued Enter")
	}
	h.advance(3*time.Minute - time.Second)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("doorbells before the raw-mode re-ring = %d, want 0", got)
	}
	h.advance(time.Second)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("doorbells after raw Enter confirmation = %d, want 1", got)
	}
}

func TestWakePiNoBridgeRejectsNegativeReRing(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.cfg.settings = defaultWakeSettings()
	h.useSettingsFile(`{"schema":1,"settings":{"re_ring_after":"-1s"}}`)
	if h.cfg.reloadSettings() {
		t.Fatal("negative re-ring delay was accepted")
	}
	if got := h.cfg.settings.reRingAfter; got != 3*time.Minute {
		t.Fatalf("last good re-ring delay = %v, want 3m", got)
	}
}

func TestWakePiNoBridgeDoesNotReRingDrained(t *testing.T) {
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
	h.drain()
	h.advance(3 * time.Minute)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("doorbells after the drain = %d, want 0", got)
	}
}

func TestWakeHoldRecoveryRequiredPrecedesParkedOffer(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	current := wakeDoorbellTestFiles(t, "pending.md")
	state := wakeDoorbellState{phase: wakeDoorbellParked, cohort: snapshotWakeFileIdentities(current), attemptBudget: 4, reminderAttempts: 4, nextParkedOffer: now.Add(wakeDoorbellAttentionRetryMax)}
	state.recordRecoveryRequired(now, current)
	if state.phase != wakeDoorbellRecoveryRequired {
		t.Fatalf("phase = %v, uncertain input must retain recovery", state.phase)
	}
	if plan := state.plan(now.Add(24*time.Hour), current); !plan.attempt || plan.nonStackingOnly {
		t.Fatalf("uncertain recovery accepted a non-stacking plan: %#v", plan)
	}
}

func TestParkedHoldRechecksWithoutCountingAnOffer(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	current := wakeDoorbellTestFiles(t, "pending.md")
	state := wakeDoorbellState{phase: wakeDoorbellParked, cohort: snapshotWakeFileIdentities(current), reminderAttempts: 4, nextParkedOffer: now}
	state.recordDialogHold(now, wakeDialogRecheck)
	deadline, ok := state.nextDeadline()
	if !ok || !deadline.Equal(now.Add(wakeDialogRecheck)) {
		t.Fatalf("held parked deadline = %v, %v; zero-delay timer would spin", deadline, ok)
	}
	if plan := state.plan(now, current); plan.attempt {
		t.Fatalf("held parked offer issued before its recheck: %#v", plan)
	}
	if plan := state.plan(deadline, current); !plan.nonStackingOnly {
		t.Fatalf("held parked offer lost its non-stacking route: %#v", plan)
	}
	if state.reminderAttempts != 4 || state.phase != wakeDoorbellParked {
		t.Fatalf("hold spent an offer: %#v", state)
	}
}

// Issue #1660: informational mail must stay readable without triggering
// a turn, even when the hook channel has to fall back to terminal input.
// sd9k: a parked cohort has no queueable delivery for a non-pi seat. The
// bridge's NotApplicable result must not fall through and type at its bound.
func TestParkedOfferWithoutBridgeTypesNothing(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.send("pending", format.PriorityNormal)
	for i := 0; h.cfg.doorbell.phase != wakeDoorbellParked && i < 20; i++ {
		h.scan(h.cfg)
		h.rings() // consume each of the original, permitted typed reminders
		h.advance(wakeDoorbellRetryMax)
	}
	if h.cfg.doorbell.phase != wakeDoorbellParked {
		t.Fatal("setup: cohort did not park")
	}
	h.now = h.deadline()
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("parked non-pi seat typed %d doorbells", got)
	}
	if got := h.cfg.doorbell.reminderAttempts; got != wakeDoorbellInitialAttemptBudget {
		t.Fatalf("typed attempt count = %d, want unchanged cap %d", got, wakeDoorbellInitialAttemptBudget)
	}
	wantNextOffer := h.now.Add(wakeDoorbellAttentionRetryMax)
	if got := h.deadline(); !got.Equal(wantNextOffer) {
		t.Fatalf("next cheap non-stacking recheck = %v", got)
	}
	h.cfg.collectPiBridgeResults() // a collected hold must not postpone a due offer
	if got := h.deadline(); !got.Equal(wantNextOffer) {
		t.Fatalf("collection moved the parked offer = %v", got)
	}
	if h.cfg.doorbell.phase != wakeDoorbellParked {
		t.Fatalf("phase = %v, want parked", h.cfg.doorbell.phase)
	}
}

func TestWakePassiveMailStaysQuietAfterHoldAndRestart(t *testing.T) {
	clearSendMailboxTestEnv(t)
	h := newWakeHoldHarness(t, wakeHoldRecommended)
	h.deliver("fyi.md", "fyi", format.PriorityLow, format.NotifyPassive, nil)
	h.cfg.publishedChannel = wakeChannelHook
	h.scan(h.cfg)
	if _, armed := h.cfg.doorbell.nextDeadline(); armed {
		t.Fatal("passive mail armed a deadline")
	}
	h.advance(time.Hour)
	h.cfg = h.newConfig(wakeHoldRecommended)
	h.cfg.publishedChannel = wakeChannelHook
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("passive backlog rang %d times through hook fallback", got)
	}

	// A stored contradictory record is still urgent, including at fallback.
	h.deliver("urgent.md", "urgent", format.PriorityUrgent, format.NotifyPassive, nil)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("urgent mail alongside passive backlog rang %d times", got)
	}
	items := runDrainJSON(t, h.root, "codex", 100, true).Drained
	if len(items) != 2 || items[0].Notify != format.NotifyPassive || items[1].Notify != format.NotifyPassive {
		t.Fatalf("drain did not include both stored messages and their intent: %+v", items)
	}
}

// Issue #1660: passive additions must leave an outstanding notification
// alone, and passive leftovers must not keep it alive.
func TestWakePassiveAdditionLeavesCohortUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phase wakeDoorbellPhase
	}{
		{"announced", wakeDoorbellAnnounced},
		{"retrying", wakeDoorbellRetrying},
		{"parked", wakeDoorbellParked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWakeHoldHarness(t, wakeHoldPolicy{})
			h.send("work", format.PriorityNormal)
			h.scan(h.cfg)
			if got := h.rings(); got != 1 {
				t.Fatalf("legacy message rang %d times", got)
			}
			h.cfg.doorbell.phase = tc.phase
			before := h.cfg.doorbell
			h.deliver("fyi.md", "fyi", format.PriorityNormal, format.NotifyPassive, nil)
			h.scan(h.cfg)
			// The parked offer's bounded wake deadline is independent of
			// passive-mail handling; all pre-existing doorbell state stays put.
			h.cfg.doorbell.nextParkedOffer = time.Time{}
			before.nextParkedOffer = time.Time{}
			if got := h.rings(); got != 0 || !reflect.DeepEqual(h.cfg.doorbell, before) {
				t.Fatalf("passive addition rang %d times and left state %+v, want %+v", got, h.cfg.doorbell, before)
			}
			if err := os.Remove(filepath.Join(fsq.AgentInboxNew(h.root, "codex"), "work.md")); err != nil {
				t.Fatal(err)
			}
			h.scan(h.cfg)
			if got := h.rings(); got != 0 || h.cfg.doorbell.phase != wakeDoorbellIdle {
				t.Fatalf("passive leftover rang %d times and left phase %v", got, h.cfg.doorbell.phase)
			}
		})
	}
}

func TestWakeHoldNormalBurstRingsOnceAtFirstDeadline(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldRecommended)
	start := h.now
	h.send("a", format.PriorityNormal)
	h.scan(h.cfg)
	h.advance(time.Minute)
	h.send("b", format.PriorityNormal)
	h.scan(h.cfg)
	h.advance(time.Minute)
	h.send("c", "") // missing priority counts as normal
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("rings before the deadline = %d, want 0", got)
	}
	if got, want := h.deadline(), start.Add(5*time.Minute); !got.Equal(want) {
		t.Fatalf("deadline = %v, want first arrival + 5m = %v", got, want)
	}

	h.now = start.Add(5*time.Minute - time.Second)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("rings one second early = %d, want 0", got)
	}
	h.now = start.Add(5 * time.Minute)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("rings at the deadline = %d, want exactly 1", got)
	}
}

func TestWakeHoldLowRingsAtItsDeadlineAndNormalPullsItEarlier(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldRecommended)
	start := h.now
	h.send("low", format.PriorityLow)
	h.scan(h.cfg)
	if got, want := h.deadline(), start.Add(30*time.Minute); !got.Equal(want) {
		t.Fatalf("low deadline = %v, want %v", got, want)
	}
	h.advance(10 * time.Minute)
	h.send("normal", format.PriorityNormal)
	h.scan(h.cfg)
	if got, want := h.deadline(), start.Add(15*time.Minute); !got.Equal(want) {
		t.Fatalf("deadline after a normal message = %v, want pulled earlier to %v", got, want)
	}
	h.advance(5 * time.Minute)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("rings at the pulled deadline = %d, want 1", got)
	}

	// Low-only mail still rings at its own finite deadline.
	h2 := newWakeHoldHarness(t, wakeHoldRecommended)
	h2.send("low", format.PriorityLow)
	h2.scan(h2.cfg)
	h2.advance(30*time.Minute - time.Second)
	h2.scan(h2.cfg)
	if got := h2.rings(); got != 0 {
		t.Fatalf("low mail rang early: %d", got)
	}
	h2.advance(time.Second)
	h2.scan(h2.cfg)
	if got := h2.rings(); got != 1 {
		t.Fatalf("low mail rings at its deadline = %d, want 1", got)
	}
}

func TestWakeHoldNormalDoesNotPullALowerHoldLater(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldRecommended)
	start := h.now
	h.send("normal", format.PriorityNormal)
	h.scan(h.cfg)
	h.advance(time.Minute)
	h.send("low", format.PriorityLow)
	h.scan(h.cfg)
	if got, want := h.deadline(), start.Add(5*time.Minute); !got.Equal(want) {
		t.Fatalf("a later low message moved the deadline to %v, want %v", got, want)
	}
}

func TestWakeHoldDrainBeforeDeadlineCancelsDoorbell(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldRecommended)
	h.send("a", format.PriorityNormal)
	h.scan(h.cfg)
	h.advance(2 * time.Minute)
	h.drain()
	h.scan(h.cfg)
	if _, ok := h.cfg.doorbell.nextDeadline(); ok {
		t.Fatal("a drained inbox kept a doorbell deadline")
	}
	h.advance(10 * time.Minute)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("rings after a drain = %d, want 0", got)
	}
}

func TestWakeHoldUrgentRingsAtOnceDuringAHold(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldRecommended)
	h.send("a", format.PriorityNormal)
	h.scan(h.cfg)
	h.advance(time.Minute)
	h.send("verdict", format.PriorityUrgent)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("rings for urgent during a normal hold = %d, want 1 at once", got)
	}
}

// Today an addition behind a parked cohort revives it only while the lifetime
// cap allows. Urgent mail must ring even when the budget is used up, and the
// same urgent message seen again must not ring again.
func TestWakeHoldUrgentRingsBehindParkedCohortWithExhaustedBudget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy wakeHoldPolicy
	}{
		{"recommended holds", wakeHoldRecommended},
		// field: urgent mail did not re-ring a parked agy doorbell
		// (2026-10-26): with both holds 0 (the default) the wake did not
		// see the addition as urgent.
		{"holds off", wakeHoldPolicy{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWakeHoldHarness(t, tc.policy)
			h.send("old", format.PriorityUrgent)
			h.scan(h.cfg)
			h.rings()
			// Park the cohort, then spend the whole lifetime budget on additions.
			for i := uint(0); h.cfg.doorbell.phase != wakeDoorbellParked && i < 20; i++ {
				h.advance(wakeDoorbellRetryMax)
				h.scan(h.cfg)
				h.rings()
			}
			if h.cfg.doorbell.phase != wakeDoorbellParked {
				t.Fatalf("setup: phase = %v, want parked", h.cfg.doorbell.phase)
			}
			h.cfg.doorbell.attemptBudget = wakeDoorbellLifetimeAttemptCap

			h.advance(time.Second)
			h.send("fresh", format.PriorityUrgent)
			h.scan(h.cfg)
			if got := h.rings(); got != 1 {
				t.Fatalf("rings for urgent behind an exhausted parked cohort = %d, want 1", got)
			}
			for i := 0; i < 20; i++ {
				h.advance(wakeDoorbellRetryMax)
				h.scan(h.cfg)
			}
			if got := h.rings(); got > 1 {
				t.Fatalf("a re-seen urgent message rang %d more times, want at most its one ladder retry", got)
			}
			if h.cfg.doorbell.phase != wakeDoorbellParked {
				t.Fatalf("phase after the ladder = %v, want parked again", h.cfg.doorbell.phase)
			}
		})
	}
}

func TestWakeHoldRestartKeepsOriginalArrival(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldRecommended)
	start := h.now
	h.send("a", format.PriorityNormal)
	h.scan(h.cfg)
	h.advance(4 * time.Minute)

	restarted := h.newConfig(wakeHoldRecommended)
	h.scan(restarted)
	if got := h.rings(); got != 0 {
		t.Fatalf("rings right after restart = %d, want 0", got)
	}
	h.cfg = restarted
	if got, want := h.deadline(), start.Add(5*time.Minute); !got.Equal(want) {
		t.Fatalf("deadline after restart = %v, want original %v (not a new full hold)", got, want)
	}
	h.advance(time.Minute)
	h.scan(restarted)
	if got := h.rings(); got != 1 {
		t.Fatalf("rings at the original deadline = %d, want 1", got)
	}
}

// With both holds at 0 the schedule is today's: the first message rings at
// once, an addition is coalesced into the retry ladder, and the ladder retries
// at 5s.
func TestWakeHoldZeroPolicyKeepsTodaysSchedule(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.send("a", format.PriorityLow)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("first message rings = %d, want 1 at once", got)
	}
	h.advance(time.Second)
	h.send("b", format.PriorityNormal)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("addition rang again inside the ladder: %d", got)
	}
	if got, want := h.deadline(), h.now.Add(wakeDoorbellRetryBase-time.Second); !got.Equal(want) {
		t.Fatalf("retry deadline = %v, want %v", got, want)
	}
	h.advance(wakeDoorbellRetryBase)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("retry rings = %d, want 1", got)
	}
}

// A file dated in the future has no trustworthy arrival time. Clamping it to
// the scan time moved the deadline later at every waker restart, so the
// doorbell could be postponed forever. Such mail gets no hold: it rings at once
// and a restart mid-hold rings again at once.
func TestWakeHoldFutureMtimeIsNeverPostponedByRestart(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldRecommended)
	start := h.now
	h.send("a", format.PriorityNormal)
	future := start.Add(time.Hour)
	path := filepath.Join(h.root, "agents", "codex", "inbox", "new", "a.md")
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("rings for a future-dated normal message = %d, want 1 at once", got)
	}

	h.advance(4 * time.Minute)
	restarted := h.newConfig(wakeHoldRecommended)
	h.scan(restarted)
	if got := h.rings(); got != 1 {
		t.Fatalf("rings after a mid-hold restart = %d, want 1 at once, not postponed", got)
	}
}

// Regression: #1008, a parked cohort revived by low mail stored the hold in
// the retry deadline. A later normal arrival could then wait 24 minutes past
// its own deadline because held additions did not pull the retry ladder forward.
func TestWakeHoldParkedAdditionCanPullHoldEarlier(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldRecommended)
	h.send("old", format.PriorityUrgent)
	h.scan(h.cfg)
	for i := 0; h.cfg.doorbell.phase != wakeDoorbellParked && i < 20; i++ {
		h.advance(wakeDoorbellRetryMax)
		h.scan(h.cfg)
	}
	if h.cfg.doorbell.phase != wakeDoorbellParked {
		t.Fatal("setup: cohort did not park")
	}
	h.rings()
	h.send("low", format.PriorityLow)
	h.scan(h.cfg)
	h.advance(time.Minute)
	normalArrival := h.now
	h.send("normal", format.PriorityNormal)
	h.scan(h.cfg)
	if got, want := h.deadline(), normalArrival.Add(5*time.Minute); !got.Equal(want) {
		t.Fatalf("deadline = %v, want normal arrival + hold = %v", got, want)
	}
	h.now = normalArrival.Add(5*time.Minute - time.Second)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("rings before normal deadline = %d, want 0", got)
	}
	h.advance(time.Second)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("rings at normal deadline = %d, want 1", got)
	}
}

// Regression: #1008, the announced-cohort hold lookup skipped filenames even
// when they identified a new physical message, so a replacement bypassed its hold.
func TestWakeHoldAnnouncedReplacementUsesNewArrival(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldRecommended)
	h.cfg.retryUntil = wakeRetryUntilInjected
	h.send("same", format.PriorityUrgent)
	h.scan(h.cfg)
	h.rings()
	// The inbox drains and a new physical file arrives before the next scan.
	h.drain()
	h.advance(time.Minute)
	h.send("same", format.PriorityNormal)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("rings for fresh normal replacement = %d, want 0", got)
	}
	if got, want := h.deadline(), h.now.Add(5*time.Minute); !got.Equal(want) {
		t.Fatalf("replacement deadline = %v, want %v", got, want)
	}
	h.advance(5 * time.Minute)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("rings at replacement deadline = %d, want 1", got)
	}
}

// useSettingsFile makes the harness wake read .wake.settings from memory: the
// settingsSource seam the running wake reads through its agent directory.
// The harness has no terminal to sample, so files here turn input deferral
// off; it is not under test.
func (h *wakeHoldHarness) useSettingsFile(raw string) {
	h.cfg.settingsSource = func() ([]byte, bool, error) {
		return []byte(raw), true, nil
	}
}

// #1014: a live settings change applies to the running wake. A hold set in
// the file holds the next normal message; a hold removed from the file rings
// an already-held cohort at the next scan.
func TestWakeSettingsLiveHoldChange(t *testing.T) {
	// Regression: #1017, a read that a concurrent wake config
	// rename changed was logged and recorded as a refused file.
	t.Run("read changed by a concurrent write is no observation", func(t *testing.T) {
		h := newWakeHoldHarness(t, wakeHoldRecommended)
		h.cfg.settingsSource = func() ([]byte, bool, error) {
			return nil, false, newWakeSnapshotReadChangedError(errors.New("wake settings changed while opening"))
		}
		var recorded []wakeSettingsAppliedStatus
		h.cfg.recordSettingsApplied = func(status wakeSettingsAppliedStatus) error {
			recorded = append(recorded, status)
			return nil
		}
		if h.cfg.reloadSettings() || len(recorded) != 0 || h.cfg.settingsObserved.seen {
			t.Fatalf("recorded = %+v, observed = %+v; want no observation", recorded, h.cfg.settingsObserved)
		}
	})

	t.Run("hold set live holds the next message", func(t *testing.T) {
		h := newWakeHoldHarness(t, wakeHoldPolicy{})
		h.useSettingsFile(`{"schema":1,"settings":{"hold_normal":"5m","defer_while_input":false}}`)
		start := h.now
		h.send("a", format.PriorityNormal)
		h.scan(h.cfg)
		if got := h.rings(); got != 0 {
			t.Fatalf("rings before the live hold = %d, want 0", got)
		}
		h.now = start.Add(5*time.Minute - time.Second)
		h.scan(h.cfg)
		if got := h.rings(); got != 0 {
			t.Fatalf("rings one second early = %d, want 0", got)
		}
		h.now = start.Add(5 * time.Minute)
		h.scan(h.cfg)
		if got := h.rings(); got != 1 {
			t.Fatalf("rings at the live hold = %d, want 1", got)
		}
	})

	// #1014 machine layer: ~/.amq/wake.settings reaches every running wake.
	t.Run("machine hold set live holds the next message", func(t *testing.T) {
		h := newWakeHoldHarness(t, wakeHoldPolicy{})
		h.useSettingsFile(`{"schema":1,"settings":{"defer_while_input":false}}`)
		h.cfg.machineSettingsSource = func() ([]byte, bool, error) {
			return []byte(`{"schema":1,"settings":{"hold_normal":"5m"}}`), true, nil
		}
		start := h.now
		h.send("a", format.PriorityNormal)
		h.scan(h.cfg)
		if got := h.rings(); got != 0 {
			t.Fatalf("rings before the machine hold = %d, want 0", got)
		}
		h.now = start.Add(5 * time.Minute)
		h.scan(h.cfg)
		if got := h.rings(); got != 1 {
			t.Fatalf("rings at the machine hold = %d, want 1", got)
		}
	})

	t.Run("hold removed live rings a held cohort", func(t *testing.T) {
		h := newWakeHoldHarness(t, wakeHoldRecommended)
		h.send("low", format.PriorityLow)
		h.scan(h.cfg)
		h.advance(time.Minute)
		h.scan(h.cfg)
		if got := h.rings(); got != 0 {
			t.Fatalf("setup: low mail rang inside its 30m hold: %d", got)
		}
		h.useSettingsFile(`{"schema":1,"settings":{"defer_while_input":false}}`)
		if !h.cfg.reloadSettings() {
			t.Fatal("reloadSettings did not report the change")
		}
		h.scan(h.cfg)
		if got := h.rings(); got != 1 {
			t.Fatalf("rings after holds were removed = %d, want 1 at once", got)
		}
	})

	// Regression: #1017, the re-time after a policy change
	// counted the messages an announced cohort already covered, so a held
	// addition rang at once after any policy change.
	t.Run("announced cohort addition keeps its hold", func(t *testing.T) {
		h := newWakeHoldHarness(t, wakeHoldRecommended)
		h.cfg.retryUntil = wakeRetryUntilInjected
		h.send("old", format.PriorityUrgent)
		h.scan(h.cfg)
		if got := h.rings(); got != 1 {
			t.Fatalf("setup: urgent rings = %d, want 1", got)
		}
		h.advance(time.Minute)
		arrival := h.now
		h.send("new", format.PriorityNormal)
		h.scan(h.cfg)
		h.useSettingsFile(`{"schema":1,"settings":{"hold_normal":"5m","hold_low":"1h","defer_while_input":false}}`)
		if !h.cfg.reloadSettings() {
			t.Fatal("reloadSettings did not report the change")
		}
		h.scan(h.cfg)
		if got := h.rings(); got != 0 {
			t.Fatalf("rings after a policy change that keeps the normal hold = %d, want 0", got)
		}
		if got, want := h.deadline(), arrival.Add(5*time.Minute); !got.Equal(want) {
			t.Fatalf("deadline = %v, want addition arrival + 5m = %v", got, want)
		}
		h.now = arrival.Add(5 * time.Minute)
		h.scan(h.cfg)
		if got := h.rings(); got != 1 {
			t.Fatalf("rings at the addition's hold = %d, want 1", got)
		}
	})
}
