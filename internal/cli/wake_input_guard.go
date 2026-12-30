package cli

import (
	"errors"
	"runtime"
	"strings"
	"time"
)

// A submit and an observed terminal drain are different evidence. Only the
// latter can qualify a reminder that sends Enter without presenting text.
// A harness also runs its submit hook for items it delivers from a queue, so
// a submit stamp never shows what the editor holds: it only keeps the guard
// armed and the terminal sampled. The same rule holds for Claude and Cursor.
type wakeInputGuard struct {
	submitTime          func() time.Time
	sample              func() (ttyInputState, error)
	installation        func() string
	plainAttempt        bool // sampling failed during this attempt; use legacy behavior until its next retry
	lastSubmit          time.Time
	lastOwnRead         time.Time
	deliveryReadSampled bool
	// staleAt is when the read that held this attempt's doorbell turns
	// stale; zero when the attempt was not held by a read.
	staleAt time.Time
}

const (
	inputGuardOff             = "off"
	inputGuardPlain           = "plain"
	inputGuardProper          = "proper (claude)"
	inputGuardNeedsHook       = "plain (run amq wake install-dialog-hook)"
	inputGuardNeedsCursorHook = "plain (run amq wake install-dialog-hook --harness cursor)"
	inputGuardLinux           = "off (Linux)"
)

type wakeInputDecision string

const (
	inputPlain    wakeInputDecision = "plain"
	inputCleanOwn wakeInputDecision = "clean_own"
	inputUnknown  wakeInputDecision = "unknown"
	inputStale    wakeInputDecision = "stale"
)

func (g *wakeInputGuard) status(settings wakeSettings) string {
	if runtime.GOOS == "linux" {
		return inputGuardLinux
	}
	if !settings.inputGuard {
		return inputGuardOff
	}
	if g == nil || !settings.deferWhileInput || settings.inputMaxHold <= 0 {
		return inputGuardPlain
	}
	return g.installation()
}

func properInputGuard(harness string) string {
	return "proper (" + harness + ")"
}

func wakeInputReadFactValue(value string) string {
	if value == "" {
		return "unknown"
	}
	return value
}

func inputGuardHasSubmit(status string) bool {
	return strings.HasPrefix(status, "proper (")
}

func wakeInputGuardValue(status string) string {
	if inputGuardHasSubmit(status) {
		return status
	}
	if status == inputGuardOff || status == inputGuardLinux {
		return inputGuardOff
	}
	return inputGuardPlain
}

var errWakeInputHeld = errors.New("terminal input was read after the doorbell text")

func (cfg *wakeConfig) beginInputAttempt() {
	if cfg.inputGuard != nil {
		cfg.inputGuard.plainAttempt = false
		cfg.inputGuard.deliveryReadSampled = false
		cfg.inputGuard.staleAt = time.Time{}
	}
}

// retryWhenInputStale moves the next attempt of a doorbell that a read held
// up to the time when that read turns stale. The guard cannot tell keys from
// other reads, such as the focus report of a tab switch, so such a read then
// holds the doorbell for the release time, not until the next, doubled step
// of the retry ladder. A later read holds it again. The attempt comes no
// sooner than the ladder's first step, so a short release time does not
// make the wake try many times a minute while the owner types.
func (cfg *wakeConfig) retryWhenInputStale(now time.Time) {
	g := cfg.inputGuard
	if g == nil || g.staleAt.IsZero() || cfg.doorbell.phase != wakeDoorbellRetrying {
		return
	}
	// staleAt comes from the terminal's read time, which has no monotonic
	// clock reading. Measure from now, so a wall clock step before the retry
	// does not move it.
	at := now.Add(g.staleAt.Sub(now))
	if floor := now.Add(wakeDoorbellRetryBase); at.Before(floor) {
		at = floor
	}
	if at.Before(cfg.doorbell.nextAttempt) {
		cfg.doorbell.nextAttempt = at
	}
}

// resumeOwedInput serves retained bytes outside a new notification.
func (cfg *wakeConfig) resumeOwedInput(output wakePayload) error {
	cfg.beginInputAttempt()
	_, err := resumeWakeInputDelivery(cfg)
	if errors.Is(err, errWakeInputHeld) {
		return deliverWakeTransientAttention(cfg, output, nil)
	}
	return err
}

func (cfg *wakeConfig) guardedInputEnabled() bool {
	mode := effectiveInjectMode(cfg)
	return cfg.inputGuard != nil && cfg.settings.inputGuard && cfg.settings.deferWhileInput && cfg.settings.inputMaxHold > 0 &&
		cfg.injectVia == "" && (mode == wakeInjectModeRaw || mode == wakeInjectModePaste)
}

// An unrelated, late hook cannot disarm a seat by replacing its stamp.
// A new wake starts with no evidence from the previous target. The stamp
// only arms the guard and keeps the terminal sampled: a harness also runs
// its submit hook for items it delivers from a queue, so the stamp never
// proves the editor is empty.
func (cfg *wakeConfig) hasCurrentSubmit() bool {
	if !cfg.guardedInputEnabled() {
		return false
	}
	return cfg.observeSubmit(cfg.inputGuard.installation())
}

// observeSubmit records the newest submit stamp and reports whether one is
// current. The stamp arms the guard; it is not evidence that the editor is
// empty, because a queued or system item runs the same submit hook.
func (cfg *wakeConfig) observeSubmit(status string) bool {
	g := cfg.inputGuard
	if !inputGuardHasSubmit(status) {
		g.lastSubmit = time.Time{}
		return false
	}
	now := cfg.wakeDoorbellNow()
	if at := g.submitTime(); at.After(g.lastSubmit) && !at.After(now) {
		g.lastSubmit = at
	}
	return !g.lastSubmit.IsZero() && !g.lastSubmit.After(now)
}

// A Darwin tty can defer assigning its read time until it is statted.
// Keep the observation current on the wake's existing two-second tick.
func (cfg *wakeConfig) observeArmedInput() {
	if cfg.inputGuard == nil {
		return
	}
	// The read fact is kept for every managed macOS terminal, also when the
	// doorbell's waiting policy is off. A submit only arms that policy.
	if !cfg.inputGuard.lastOwnRead.IsZero() || cfg.guardedInputEnabled() && cfg.hasCurrentSubmit() {
		_, _ = cfg.inputGuard.sample()
	}
}

// inputEmptyFact reports whether the terminal's last read was the wake's own
// completed write. It is independent of input_guard: that setting controls
// whether a doorbell waits, not whether this fact is recorded. Any missing or
// unusable read time fails closed; quiet time is not evidence.
func (cfg *wakeConfig) inputReadFact() string {
	if cfg.inputGuard == nil {
		return "unavailable"
	}
	if cfg.inputGuard.lastOwnRead.IsZero() {
		return "no_own_write"
	}
	clean, err := cfg.inputEmptyFact()
	if err != nil {
		return "unknown"
	}
	if !clean {
		return "changed"
	}
	return "clean_own"
}

func (cfg *wakeConfig) inputEmptyFact() (bool, error) {
	if runtime.GOOS != "darwin" || cfg.inputGuard == nil {
		return false, errors.New("a usable macOS terminal read time is unavailable")
	}
	g := cfg.inputGuard
	if g.lastOwnRead.IsZero() {
		return false, nil
	}
	state, err := g.sample()
	if err == nil && state.pendingBytes > 0 {
		rawInjectSleep(rawInjectDrainPollInterval)
		state, err = g.sample()
	}
	now := cfg.wakeDoorbellNow()
	if err != nil || !state.hasLastRead || state.lastRead.IsZero() || state.lastRead.After(now) {
		return false, errors.New("the terminal read time is unusable")
	}
	if state.pendingBytes > 0 || g.lastOwnRead.After(now) {
		return false, nil
	}
	return !state.lastRead.After(g.lastOwnRead), nil
}

func (cfg *wakeConfig) inputDecision(owedEnter bool, status string) wakeInputDecision {
	if cfg.inputGuard == nil || cfg.inputGuard.plainAttempt || !cfg.guardedInputEnabled() {
		return inputPlain
	}
	g := cfg.inputGuard
	armed := cfg.observeSubmit(status)
	if !owedEnter && !armed && g.lastOwnRead.IsZero() {
		// No fact about this terminal yet: the quiet window decides.
		return inputPlain
	}
	state, err := g.sample()
	if err == nil && state.pendingBytes > 0 {
		// Give the reader one short chance to consume queued bytes.
		rawInjectSleep(rawInjectDrainPollInterval)
		state, err = g.sample()
	}
	now := cfg.wakeDoorbellNow()
	if err != nil || !state.hasLastRead || state.lastRead.IsZero() || state.lastRead.After(now) {
		g.plainAttempt = true
		return inputPlain
	}
	if state.pendingBytes > 0 {
		return inputUnknown
	}
	if owedEnter && g.lastOwnRead.IsZero() {
		// The wake's last write was never seen read, so an Enter could
		// follow bytes the reader has not taken.
		return inputUnknown
	}
	if !g.lastOwnRead.After(now) && !state.lastRead.After(g.lastOwnRead) {
		return inputCleanOwn
	}
	if stale := cfg.staleReleaseFor(); stale > 0 {
		if now.Sub(state.lastRead) >= stale {
			return inputStale
		}
		if !owedEnter {
			// Staleness releases only a full doorbell, never an owed Enter.
			g.staleAt = state.lastRead.Add(stale)
		}
	}
	return inputUnknown
}

// hookStaleReleaseTime is the minimum wait before a hook-doorbell seat
// releases a held doorbell as stale. The harness hook delivers the mail at
// the turn end or while idle, so the wake can wait; a shorter release joins
// the doorbell with a half-typed draft. The limit keeps a seat with a
// broken hook reachable.
const hookStaleReleaseTime = 5 * time.Minute

// staleReleaseFor reports the release time for a held doorbell: 0 stays 0
// (never); the hook channel waits at least hookStaleReleaseTime; any other
// channel keeps the setting as the release time.
func (cfg *wakeConfig) staleReleaseFor() time.Duration {
	stale := cfg.settings.inputStaleFor
	if stale <= 0 || cfg.publishedChannel != wakeChannelHook {
		return stale
	}
	if stale > hookStaleReleaseTime {
		return stale
	}
	return hookStaleReleaseTime
}

// enterHeld reports whether an Enter that carries no text must not be
// written: terminal input was read since the wake's own last write, so the
// editor can hold text that is not the wake's. Staleness does not release
// such an Enter; it releases only a full doorbell. A seat with no usable
// sample keeps the plain wake's Enter.
func (cfg *wakeConfig) enterHeld() bool {
	switch cfg.inputDecision(true, cfg.inputGuard.status(cfg.settings)) {
	case inputUnknown, inputStale:
		return true
	}
	return false
}

// reminderHold reports whether a cohort the wake already presented must not
// ring again yet, and when to look again. With the guard on, a reminder is a
// full doorbell, and it comes no sooner than input_stale_for after the wake's
// last terminal write was read; with input_stale_for 0 it does not come. A
// seat with no recorded own read has no such fact and keeps the earlier
// reminder.
func (cfg *wakeConfig) reminderHold(now time.Time) (time.Duration, bool) {
	if !cfg.guardedInputEnabled() || cfg.inputGuard.lastOwnRead.IsZero() {
		return 0, false
	}
	stale := cfg.staleReleaseFor()
	if stale <= 0 {
		return wakeDoorbellRetryMax, true
	}
	if wait := cfg.inputGuard.lastOwnRead.Add(stale).Sub(now); wait > 0 {
		// Look again soon: a change of input_guard or input_stale_for must
		// apply to a cohort that is already held.
		return min(wait, wakeDoorbellRetryBase), true
	}
	return 0, false
}

// An incomplete paste drain supplies no proof for a following Enter.
func (cfg *wakeConfig) samplePasteDrain() {
	_, _, _ = cfg.waitRawDrain(rawInjectCRDrainTimeout, rawInjectDrainPollInterval)
}

func (cfg *wakeConfig) sampleOwnRead() {
	if cfg.inputGuard == nil {
		return
	}
	state, err := cfg.inputGuard.sample()
	if err == nil && state.pendingBytes == 0 && state.hasLastRead && !state.lastRead.IsZero() && !state.lastRead.After(cfg.wakeDoorbellNow()) {
		cfg.inputGuard.lastOwnRead = state.lastRead
	}
}

func (cfg *wakeConfig) waitRawDrain(timeout, poll time.Duration) (time.Duration, bool, error) {
	if !cfg.guardedInputEnabled() || !cfg.inputDelivery.guardInput || cfg.inputGuard.plainAttempt {
		waited, drained, err := waitForRawInputDrained(timeout, poll)
		if cfg.inputGuard != nil && !cfg.inputGuard.deliveryReadSampled {
			cfg.inputGuard.deliveryReadSampled = true
			cfg.sampleOwnRead()
		}
		return waited, drained, err
	}
	g := cfg.inputGuard
	samplePending := func() (int, error) {
		state, err := g.sample()
		if err == nil && state.pendingBytes == 0 && state.hasLastRead && !state.lastRead.IsZero() && !state.lastRead.After(cfg.wakeDoorbellNow()) {
			g.lastOwnRead = state.lastRead
		}
		return state.pendingBytes, err
	}
	waited, drained, err := waitForInputQueueDrain(samplePending, time.Now, time.Sleep, timeout, poll)
	if err != nil {
		g.plainAttempt = true
		return waitForRawInputDrained(timeout-waited, poll)
	}
	if drained {
		// The queue can empty before the reader marks the read on return.
		// Keep the first timestamp if input is queued at the settled sample.
		rawInjectSleep(poll)
		_, _ = samplePending()
	}
	return waited, drained, nil
}
