package cli

import (
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
)

// A submit and an observed terminal drain are different evidence. Only the
// latter can qualify a reminder that sends Enter without presenting text.
// A harness also runs its submit hook for items it delivers from a queue, so
// a submit stamp never shows what the editor holds: it only keeps the guard
// armed and the terminal sampled. The same rule holds for Claude and Cursor.
type wakeInputGuard struct {
	submitTime      func() time.Time
	sample          func() (ttyInputState, error)
	installation    func() string
	plainAttempt    bool // sampling failed during this attempt; use legacy behavior until its next retry
	lastSubmit      time.Time
	lastOwnRead     time.Time
	factOwnRead     time.Time
	futureRead      time.Time
	futureSince     time.Time
	factNeedsSample bool
	// staleAt is when the read that held this attempt's doorbell turns
	// stale; zero when the attempt was not held by a read.
	staleAt   time.Time
	staleKind string

	lastKeyAt          atomic.Int64
	ownWrite           atomic.Bool
	ownBytes           atomic.Int64
	ownBytesUntil      atomic.Int64
	stopArrivals       func() error
	draftSensorRunning atomic.Bool
}

func (g *wakeInputGuard) lastKeyAtTime() time.Time {
	at := g.lastKeyAt.Load()
	if at == 0 {
		return time.Time{}
	}
	return time.Unix(0, at)
}

func (g *wakeInputGuard) noteOwnDoorbellWrite(count int, now time.Time) {
	g.ownBytes.Add(int64(count))
	g.ownBytesUntil.Store(now.Add(wakeOwnArrivalWindow).UnixNano())
}

func (g *wakeInputGuard) draftSensorFailed() bool {
	return g != nil && !g.draftSensorRunning.Load()
}

func (g *wakeInputGuard) Close() error {
	if g == nil {
		return nil
	}
	g.draftSensorRunning.Store(false)
	if g.stopArrivals == nil {
		return nil
	}
	stop := g.stopArrivals
	g.stopArrivals = nil
	return stop()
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
		cfg.inputGuard.staleAt = time.Time{}
		cfg.inputGuard.staleKind = ""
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

// setInputHold records the release and its visibility kind without changing
// the read evidence or the release decision.
func (cfg *wakeConfig) setInputHold(at time.Time, kind string) {
	cfg.inputGuard.staleAt = at
	cfg.inputGuard.staleKind = kind
}

func wakeInputHoldText(kind string) string {
	if kind == "read" {
		return "recent terminal input"
	}
	return kind
}

func activeWakeInputHold(kind, until string, now time.Time) (string, time.Time) {
	if kind != "draft" && kind != "read" {
		return "", time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, until)
	if err != nil || !at.After(now) {
		return "", time.Time{}
	}
	return kind, at.UTC()
}

// resumeOwedInput serves retained bytes outside a new notification.
func (cfg *wakeConfig) resumeOwedInput(output wakePayload) error {
	cfg.beginInputAttempt()
	if cfg.inputGuard != nil {
		cfg.inputGuard.ownWrite.Store(true)
		defer cfg.inputGuard.ownWrite.Store(false)
	}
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
	if !cfg.guardedInputEnabled() || cfg.inputGuard == nil {
		return
	}
	previousSubmit := cfg.inputGuard.lastSubmit
	if cfg.hasCurrentSubmit() || !cfg.inputGuard.lastOwnRead.IsZero() {
		state, err := cfg.inputGuard.sample()
		if cfg.inputGuard.lastSubmit.After(previousSubmit) {
			if err != nil {
				// Retry the new submit on the next tick instead of consuming it
				// without the read sample needed to retime the active hold.
				cfg.inputGuard.lastSubmit = previousSubmit
				return
			}
			cfg.retimeInputHold(state)
		}
	}
}

func (cfg *wakeConfig) retimeInputHold(state ttyInputState) {
	g := cfg.inputGuard
	if g.staleAt.IsZero() || cfg.doorbell.phase != wakeDoorbellRetrying || !state.hasLastRead || state.lastRead.IsZero() {
		return
	}
	now := cfg.wakeDoorbellNow()
	base := state.lastRead
	if base.After(now) {
		base = g.seenFutureRead(base, now)
	}
	if release, kind, ok := cfg.staleReleaseAt(state.lastRead, base, true); ok {
		cfg.setInputHold(release, kind)
		cfg.retryWhenInputStale(now)
		persistWakeDoorbellStatusBestEffort(cfg)
	}
}

// inputReadFact reports the last-read evidence without a second sample or
// sleep inside the wake loop. Quiet time is not evidence of an empty editor.
func (cfg *wakeConfig) inputReadFact() string {
	return cfg.inputReadFactForOS(runtime.GOOS)
}

func (cfg *wakeConfig) inputReadFactForOS(goos string) string {
	return cfg.inputReadFactForOSWithPending(goos, false)
}

func (cfg *wakeConfig) inputReadFactForOSWithPending(goos string, ownExitPending bool) string {
	if goos != "darwin" || cfg.inputGuard == nil {
		return "unavailable"
	}
	g := cfg.inputGuard
	if !ownExitPending && (cfg.inputDelivery.pending() || g.factNeedsSample) {
		return "unknown"
	}
	if g.factOwnRead.IsZero() {
		return "no_own_write"
	}
	state, err := g.sample()
	now := cfg.wakeDoorbellNow()
	if err != nil || !state.hasLastRead || state.lastRead.IsZero() || state.lastRead.After(now) || g.factOwnRead.After(now) {
		return "unknown"
	}
	if state.pendingBytes > 0 || !state.lastRead.Equal(g.factOwnRead) {
		return "changed"
	}
	return "clean_own"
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
	if err != nil || !state.hasLastRead || state.lastRead.IsZero() {
		g.plainAttempt = true
		return inputPlain
	}
	if state.pendingBytes == 0 && !g.lastOwnRead.IsZero() && state.lastRead.Equal(g.lastOwnRead) {
		g.futureRead, g.futureSince = time.Time{}, time.Time{}
		return inputCleanOwn
	}
	if !state.lastRead.After(now) {
		g.futureRead, g.futureSince = time.Time{}, time.Time{}
	}
	if state.lastRead.After(now) {
		// A clock step can leave a valid read stamp in the future. Its age is
		// unknown, so the release time runs from when the wake first saw it.
		since := g.seenFutureRead(state.lastRead, now)
		if release, kind, ok := cfg.staleReleaseAt(state.lastRead, since, armed); ok && state.pendingBytes == 0 {
			if !now.Before(release) {
				return inputStale
			}
			if !owedEnter {
				cfg.setInputHold(release, kind)
			}
		}
		return inputUnknown
	}
	if state.pendingBytes > 0 {
		return inputUnknown
	}
	if owedEnter && g.lastOwnRead.IsZero() {
		// The wake's last write was never seen read, so an Enter could
		// follow bytes the reader has not taken.
		return inputUnknown
	}
	if release, kind, ok := cfg.staleReleaseAt(state.lastRead, state.lastRead, armed); ok {
		if !now.Before(release) {
			return inputStale
		}
		if !owedEnter {
			// Staleness releases only a full doorbell, never an owed Enter.
			cfg.setInputHold(release, kind)
		}
	}
	return inputUnknown
}

// seenFutureRead reports when the wake first saw read, a stamp after now.
// The guard keeps this time for one stamp only, so callers pass the
// terminal's current last read.
func (g *wakeInputGuard) seenFutureRead(read, now time.Time) time.Time {
	if !read.Equal(g.futureRead) {
		g.futureRead, g.futureSince = read, now
	}
	return g.futureSince
}

// wakeOwnArrivalWindow bounds suppression of wake-owned bytes. A fast
// reader can consume them before kqueue reports an event, so the count must
// not suppress later user input forever.
const wakeOwnArrivalWindow = 100 * time.Millisecond

// hookStaleReleaseTime is the minimum wait before a hook-doorbell seat
// releases a held doorbell as stale. The harness hook delivers the mail at
// the turn end or while idle, so the wake can wait; a shorter release joins
// the doorbell with a half-typed draft. The limit keeps a seat with a
// broken hook reachable.
const hookStaleReleaseTime = 5 * time.Minute

// staleReleaseFor reports the configured release time for a held doorbell:
// 0 stays 0 (never), and the hook channel waits at least
// hookStaleReleaseTime.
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

// SHORTCUT: Darwin read stamps have one-second granularity and watcher delivery
// can trail the submit hook by another second. A real one-key draft typed within
// this two-second window with a later-second or stale read stamp is treated as
// Enter and is not held. Exact harness key events or a tty API with sub-second read
// ordering can remove the grace.
const submitEnterGrace = 2 * time.Second

// staleReleaseAt combines the ordinary read wait with the likely-draft wait.
// base is the first observation time for a future terminal read.
func (cfg *wakeConfig) staleReleaseAt(read, base time.Time, armed bool) (time.Time, string, bool) {
	stale := cfg.staleReleaseFor()
	if stale <= 0 {
		return time.Time{}, "", false
	}
	release, kind := base.Add(stale), "read"
	g := cfg.inputGuard
	if armed && g.draftKeyAfterSubmit(read) && g.draftSensorRunning.Load() {
		keyAt := g.lastKeyAtTime()
		if keyAt.After(g.lastSubmit) {
			kind = "draft"
			if keyAt.After(cfg.wakeDoorbellNow()) {
				keyAt = base
			}
			if draftRelease := keyAt.Add(hookStaleReleaseTime); draftRelease.After(release) {
				release = draftRelease
			}
		}
	}
	return release, kind, true
}

func (g *wakeInputGuard) draftKeyAfterSubmit(read time.Time) bool {
	keyAt := g.lastKeyAtTime()
	if !keyAt.After(g.lastSubmit) || !read.After(g.lastSubmit) {
		return false
	}
	if !keyAt.Before(g.lastSubmit.Add(submitEnterGrace)) {
		return true
	}
	// A later-second read stamp, or one earlier than the watcher key, cannot
	// order Enter against the submit. Same-second evidence at or after the key
	// keeps Enter followed by real typing on the draft hold.
	return !read.Before(keyAt) && !read.Truncate(time.Second).After(g.lastSubmit.Truncate(time.Second))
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
	since := cfg.inputGuard.lastOwnRead
	if since.After(now) {
		// The clock was set back, so the own stamp has no age. Count from the
		// terminal's current last read, as inputDecision does: with two stamps,
		// each check would restart the time of the other.
		if state, err := cfg.inputGuard.sample(); err == nil && state.hasLastRead && !state.lastRead.IsZero() {
			since = state.lastRead
		}
		if since.After(now) {
			since = cfg.inputGuard.seenFutureRead(since, now)
		}
	}
	if wait := since.Add(stale).Sub(now); wait > 0 {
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
	// The queue can empty before the editor marks its read.
	rawInjectSleep(rawInjectDrainPollInterval)
	state, err := cfg.inputGuard.sample()
	if err == nil && state.pendingBytes == 0 && state.hasLastRead && !state.lastRead.IsZero() && !state.lastRead.After(cfg.wakeDoorbellNow()) {
		cfg.inputGuard.factOwnRead = state.lastRead
		cfg.inputGuard.factNeedsSample = false
	}
}

func (cfg *wakeConfig) waitRawDrain(timeout, poll time.Duration) (time.Duration, bool, error) {
	if !cfg.guardedInputEnabled() || !cfg.inputDelivery.guardInput || cfg.inputGuard.plainAttempt {
		return waitForRawInputDrained(timeout, poll)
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
