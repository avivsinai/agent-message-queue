package cli

import (
	"os"
	"time"
)

type wakeDoorbellPhase uint8

const (
	wakeDoorbellIdle wakeDoorbellPhase = iota
	wakeDoorbellRetrying
	wakeDoorbellParked
	wakeDoorbellAnnounced
	wakeDoorbellRecoveryRequired
)

const (
	wakeDoorbellRetryBase          = 5 * time.Second
	wakeDoorbellAttentionRetryBase = 30 * time.Second
	wakeDoorbellRetryMax           = 2 * time.Minute
	wakeDoorbellAttentionRetryMax  = 15 * time.Minute

	// Repeated synthetic input is not consumer-safe: queueing consumers may
	// retain every identical reminder and flush them as one later turn. Bound
	// an unchanged cohort, while leaving additions a small finite chance to
	// announce genuinely new work.
	wakeDoorbellInitialAttemptBudget = uint(4)
	wakeDoorbellLifetimeAttemptCap   = uint(8)
)

type wakeDoorbellState struct {
	phase                 wakeDoorbellPhase
	cohort                map[string]*wakeFileIdentity
	presentationConfirmed bool
	attempts              uint
	reminderAttempts      uint
	parkedOffers          uint
	// promotedOffer records the one full raw/paste attempt already charged
	// to this parked cohort. It is process-local, like the retry ladder.
	promotedOffer                bool
	attemptBudget                uint
	nextAttempt                  time.Time
	nextParkedOffer              time.Time
	additionAttemptFloor         time.Time
	transientAttentionAttempts   uint
	nextTransientAttention       time.Time
	recoveryPending              bool
	recoveryAttentionUndelivered bool
	// The held-doorbell notice has its own attention ladder, so input
	// deferral never delays the first notice of a hold. New messages do not
	// make a notice due: only the ladder paces it.
	heldNoticeAttempts uint
	nextHeldNotice     time.Time
	// holdUntil delays a new announcement, including an addition that revives
	// a parked cohort. It is separate from the delivery retry deadline.
	holdUntil time.Time
	// holdSkip is the skip set holdUntil was computed with: the cohort an
	// announced or parked ladder already covered. A live hold-policy change
	// recomputes holdUntil with it, so covered messages do not count again.
	holdSkip map[string]*wakeFileIdentity
	// reRingBase is the first terminal attempt's time while one delayed
	// undrained re-ring is pending. Zero means no pending re-ring.
	reRingBase   time.Time
	reRingCohort map[string]*wakeFileIdentity
	// SHORTCUT: the once-only cap is process-local. Persist reRingUsed per
	// cohort if duplicate re-rings after a wake restart become a problem.
	reRingUsed bool
}

type wakeDoorbellPlan struct {
	attempt             bool
	prompt              string
	submitOnly          bool
	contentChange       bool
	progress            bool
	nonStackingOnly     bool
	promotedParkedOffer bool
}

// planHeld is plan with hold-by-priority. holds maps an inbox file name to
// its hold; nil means no holds, which is exactly plan().
func (state *wakeDoorbellState) planHeld(
	now time.Time,
	current map[string]os.FileInfo,
	holds map[string]wakeHold,
) wakeDoorbellPlan {
	if len(current) == 0 {
		state.reset()
		return wakeDoorbellPlan{}
	}
	if state.phase == wakeDoorbellAnnounced {
		previous := state.cohort
		if state.reconcileAnnouncedCohort(current) {
			state.holdUntil = earliestWakeHold(holds, current, previous)
			state.holdSkip = previous
			if state.holdActive(now) {
				return wakeDoorbellPlan{}
			}
			state.holdUntil = time.Time{}
			return wakeDoorbellPlan{attempt: true, prompt: coopWakeDoorbell}
		}
		return wakeDoorbellPlan{}
	}

	progress := state.phase != wakeDoorbellIdle && wakeCohortProgressed(state.cohort, current)
	contentChange := false
	if progress {
		state.reset()
	} else if state.phase != wakeDoorbellIdle && wakeCohortExpanded(state.cohort, current) {
		contentChange = true
		added := earliestWakeHold(holds, current, state.cohort)
		urgent := wakeAdditionUrgent(holds, current, state.cohort)
		// Additions extend the pending obligation without resetting its retry
		// ladder, but pull its deadline forward to the delivery floor because
		// the new information has not been announced yet. One outstanding
		// "drain everything" doorbell covers the whole current cohort, so N
		// unread messages do not need N doorbells.
		//
		// Hold-by-priority: before the first doorbell an addition may only
		// pull the hold deadline earlier. After a doorbell, a held addition
		// rides on the retry ladder; only urgent mail (or mail whose hold is
		// over, or no hold at all) pulls the ladder forward. Urgent mail
		// also revives a parked cohort past the attempt budget.
		switch {
		case state.phase == wakeDoorbellParked && urgent:
			state.reviveParkedCohortForUrgent(current)
			state.supersedeUndrainedReRing()
			state.nextAttempt = now
		case state.phase == wakeDoorbellParked:
			parked := state.cohort
			if state.reviveParkedCohort(current) {
				if state.holdsAddition(added, now) {
					state.holdUntil = added
					state.holdSkip = parked
				} else {
					state.pullForwardForAddition(now)
				}
			}
		default:
			state.arm(current)
			switch {
			case !state.holdUntil.IsZero():
				if !added.IsZero() && added.Before(state.holdUntil) {
					state.holdUntil = added
				}
			case urgent:
				state.supersedeUndrainedReRing()
				state.nextAttempt = now
			case !state.holdsAddition(added, now):
				state.pullForwardForAddition(now)
			}
		}
	}
	if state.phase == wakeDoorbellIdle {
		state.arm(current)
		state.holdUntil = earliestWakeHold(holds, current, nil)
		state.holdSkip = nil
	}
	// Parked stops the ordinary typed retry ladder. The first bound may
	// promote one built-in raw/paste reminder; other offers stay non-stacking.
	if state.phase == wakeDoorbellParked {
		if len(state.cohort) > 0 && !now.Before(state.nextParkedOffer) {
			return wakeDoorbellPlan{attempt: true, prompt: coopWakeDoorbell, nonStackingOnly: true}
		}
		return wakeDoorbellPlan{}
	}
	if state.holdActive(now) {
		return wakeDoorbellPlan{}
	}
	state.holdUntil = time.Time{}
	if state.attempts > 0 && now.Before(state.nextAttempt) {
		return wakeDoorbellPlan{}
	}

	return wakeDoorbellPlan{
		attempt:       true,
		prompt:        coopWakeDoorbell,
		submitOnly:    state.presentationConfirmed, // candidate; delivery rechecks terminal input before Enter
		contentChange: contentChange,
		progress:      progress,
	}
}

// reholdForPolicy re-times a pending hold after a live hold-policy change.
// holds is the current scan's holds under the new policy. A longer hold
// extends the deadline from each message's arrival; a shorter or disabled
// hold can make it due now, and the planHeld call that follows in the same
// scan rings. Without a pending hold (none set, or an attempt already made)
// the retry policy owns the schedule and nothing changes.
func (state *wakeDoorbellState) reholdForPolicy(
	current map[string]os.FileInfo,
	holds map[string]wakeHold,
) {
	if state.phase != wakeDoorbellRetrying || state.holdUntil.IsZero() {
		return
	}
	state.holdUntil = earliestWakeHold(holds, current, state.holdSkip)
}

// holdActive reports whether hold-by-priority delays a new announcement.
func (state *wakeDoorbellState) holdActive(now time.Time) bool {
	return !state.holdUntil.IsZero() && now.Before(state.holdUntil)
}

// holdsAddition reports whether an addition's hold (zero = none) has not
// elapsed, so the addition should wait for the existing retry ladder.
func (state *wakeDoorbellState) holdsAddition(added, now time.Time) bool {
	return !added.IsZero() && now.Before(added)
}

func (state *wakeDoorbellState) arm(current map[string]os.FileInfo) {
	state.phase = wakeDoorbellRetrying
	state.cohort = snapshotWakeFileIdentities(current)
	state.presentationConfirmed = false
	state.promotedOffer = false
	if state.attemptBudget == 0 {
		state.attemptBudget = wakeDoorbellInitialAttemptBudget
	}
}

func (state *wakeDoorbellState) confirmPresentation() {
	state.presentationConfirmed = true
}

func (state *wakeDoorbellState) recordAttempt(now time.Time) {
	// Only a promoted terminal attempt records directly from parked. A
	// non-stacking Pi bridge offer uses recordParkedOffer instead.
	promoted := state.phase == wakeDoorbellParked && !state.promotedOffer
	if promoted {
		state.promotedOffer = true
	}
	if state.attemptBudget == 0 {
		state.attemptBudget = wakeDoorbellInitialAttemptBudget
	}
	state.recordAttemptWithBase(now, wakeDoorbellRetryBase, wakeDoorbellRetryMax)
	state.reminderAttempts++
	if state.reminderAttempts >= state.attemptBudget {
		state.parkCurrentCohort(now)
	}
}

// reconcileAnnouncedCohort applies the announced-phase cohort rules shared by
// plan() and the deferred interrupt path. A replaced physical file keeps its
// name but is a message the agent has never seen; it re-arms like an
// addition, not like a drain. Progress alone re-snapshots the cohort to what
// remains. It reports whether the ladder was re-armed.
func (state *wakeDoorbellState) reconcileAnnouncedCohort(current map[string]os.FileInfo) bool {
	if wakeCohortExpanded(state.cohort, current) ||
		wakeCohortReplacedInPlace(state.cohort, current) {
		state.arm(current)
		return true
	}
	if wakeCohortProgressed(state.cohort, current) {
		state.recordInjected(current)
	}
	return false
}

// reviveParkedCohort applies the parked-phase addition rule shared by plan()
// and the deferred interrupt path: the parked cohort adopts the expanded
// content, and the ladder revives only while the lifetime attempt budget
// allows another announcement. It reports whether the ladder revived.
func (state *wakeDoorbellState) reviveParkedCohort(current map[string]os.FileInfo) bool {
	state.cohort = snapshotWakeFileIdentities(current)
	state.presentationConfirmed = false
	if state.attemptBudget >= wakeDoorbellLifetimeAttemptCap || state.reminderAttempts >= wakeDoorbellLifetimeAttemptCap {
		return false
	}
	state.promotedOffer = false
	state.attemptBudget++
	state.parkedOffers = 0
	state.nextParkedOffer = time.Time{}
	state.phase = wakeDoorbellRetrying
	return true
}

// reviveParkedCohortForUrgent revives a parked cohort for new urgent mail
// regardless of the lifetime attempt cap, with exactly one more attempt. The
// urgent message joins the cohort snapshot, so seeing it again is not an
// addition and cannot revive the cohort again.
func (state *wakeDoorbellState) reviveParkedCohortForUrgent(current map[string]os.FileInfo) {
	state.cohort = snapshotWakeFileIdentities(current)
	state.presentationConfirmed = false
	state.promotedOffer = false
	state.attemptBudget = state.reminderAttempts + 1
	state.parkedOffers = 0
	state.nextParkedOffer = time.Time{}
	state.phase = wakeDoorbellRetrying
}

// reconcileDeferredCohort applies plan()'s announced/parked cohort rules for
// attempts recorded outside a plan() pass — the interrupt path injects before
// the doorbell plan runs. A deferred provider outcome must leave the retry
// ladder armed for cohort content the agent has not seen; without this, a
// deferred attempt recorded in the announced or parked phase writes into
// state nextDeadline() never reads and the doorbell stalls until an unrelated
// inbox event. The caller advances the retry deadline afterwards, so no
// pull-forward happens here.
func (state *wakeDoorbellState) reconcileDeferredCohort(current map[string]os.FileInfo, holds map[string]wakeHold) {
	if len(current) == 0 {
		return
	}
	switch state.phase {
	case wakeDoorbellAnnounced:
		state.reconcileAnnouncedCohort(current)
	case wakeDoorbellParked:
		if wakeCohortProgressed(state.cohort, current) {
			// plan(): progress on a parked cohort (a drain or an in-place
			// replacement) resets the ladder and arms the remaining cohort
			// fresh.
			state.reset()
			state.arm(current)
			return
		}
		if wakeCohortExpanded(state.cohort, current) {
			if wakeAdditionUrgent(holds, current, state.cohort) {
				state.reviveParkedCohortForUrgent(current)
			} else {
				state.reviveParkedCohort(current)
			}
		}
	}
}

// recordDialogHold re-checks a doorbell held for an open dialog after
// recheck. It is not an attempt: the backoff, the reminder budget and the
// presentation state stay as they are.
func (state *wakeDoorbellState) recordDialogHold(now time.Time, recheck time.Duration) {
	state.holdUntil = time.Time{}
	state.holdSkip = nil
	if state.phase == wakeDoorbellParked {
		// A hold is not an offer. Its due offer rechecks on the ordinary hold
		// cadence without consuming another reminder.
		state.nextParkedOffer = now.Add(recheck)
		return
	}
	state.nextAttempt = now.Add(recheck)
}

func (state *wakeDoorbellState) recordDeferredInputAttempt(now time.Time) {
	if state.phase == wakeDoorbellParked {
		// A draft that keeps delivery busy is not an offer: keep the parked
		// cadence and its unspent promotion instead of polling on the retry
		// ladder and writing a ledger record pair every two minutes.
		state.nextParkedOffer = now.Add(wakeDoorbellAttentionRetryMax)
		return
	}
	state.recordAttemptWithBase(now, wakeDoorbellRetryBase, wakeDoorbellRetryMax)
}

// parkCurrentCohort is the acknowledgement seam: a future injected-ack policy
// can park the acknowledged cohort here without changing the budget model.
func (state *wakeDoorbellState) parkCurrentCohort(now time.Time) {
	state.phase = wakeDoorbellParked
	state.reRingBase = time.Time{}
	state.reRingCohort = nil
	state.nextAttempt = time.Time{}
	state.nextParkedOffer = now.Add(wakeDoorbellAttentionRetryMax)
}

// scheduleUndrainedReRing allows one full doorbell after a terminal write
// that reached the transport but left its message undrained. The next
// attempt consumes the remaining budget and parks the cohort again.
// SHORTCUT: a coop restart drops the pending re-ring. Persist the pending
// delay if restarts must preserve it.
func (state *wakeDoorbellState) scheduleUndrainedReRing(now time.Time, after time.Duration) {
	if after <= 0 {
		state.parkCurrentCohort(now)
		return
	}
	state.reRingBase = now
	state.reRingCohort = state.cohort
	state.reRingUsed = true
	state.attemptBudget = state.reminderAttempts + 1
	state.nextAttempt = now.Add(after)
	state.nextParkedOffer = time.Time{}
}

// retimeUndrainedReRing applies a live delay change to the same first
// attempt. Disabling it cancels the pending write and parks the cohort.
func (state *wakeDoorbellState) retimeUndrainedReRing(now time.Time, after time.Duration) {
	if state.reRingBase.IsZero() {
		return
	}
	if after <= 0 {
		state.cohort = state.reRingCohort
		state.parkCurrentCohort(now)
		return
	}
	state.attemptBudget = state.reminderAttempts + 1
	state.nextAttempt = state.reRingBase.Add(after)
}

func (state wakeDoorbellState) reRingPending() bool {
	return !state.reRingBase.IsZero()
}

// Parked offers are separate from the reminder lifetime budget. Presence
// combines them with reminderAttempts for its visible parked-attempt total.
func (state *wakeDoorbellState) recordParkedOffer(now time.Time) {
	state.parkedOffers++
	state.nextParkedOffer = now.Add(wakeDoorbellAttentionRetryMax)
}

func (state *wakeDoorbellState) recordInjected(current map[string]os.FileInfo) {
	state.reset()
	state.phase = wakeDoorbellAnnounced
	state.cohort = snapshotWakeFileIdentities(current)
}

func (state *wakeDoorbellState) recordAttentionAttempt(now time.Time) {
	state.recordAttemptWithBase(
		now,
		wakeDoorbellAttentionRetryBase,
		wakeDoorbellAttentionRetryMax,
	)
	if state.phase == wakeDoorbellParked {
		state.nextParkedOffer = state.nextAttempt
	}
	// Additions join the continuously unread cohort and are rendered at its
	// existing attention deadline. Pulling every decayed retry back to the
	// 30-second floor lets a steady arrival stream defeat the attention ladder.
	state.additionAttemptFloor = time.Time{}
}

func (state *wakeDoorbellState) transientAttentionDue(now time.Time) bool {
	return state.nextTransientAttention.IsZero() ||
		!now.Before(state.nextTransientAttention)
}

func (state *wakeDoorbellState) recordTransientAttentionAttempt(now time.Time) {
	state.transientAttentionAttempts++
	state.nextTransientAttention = now.Add(cappedExponentialBackoff(
		state.transientAttentionAttempts,
		wakeDoorbellAttentionRetryBase,
		wakeDoorbellAttentionRetryMax,
	))
}

// heldNoticeDue reports whether a dialog-held doorbell shows its notice now:
// at the first held attempt, then on the attention ladder (30 s doubling to
// 15 min). A turn-scoped marker holds through ordinary work, so a new
// message alone never makes it due.
func (state *wakeDoorbellState) heldNoticeDue(now time.Time) bool {
	return state.nextHeldNotice.IsZero() || !now.Before(state.nextHeldNotice)
}

func (state *wakeDoorbellState) recordHeldNotice(now time.Time) {
	state.heldNoticeAttempts++
	state.nextHeldNotice = now.Add(cappedExponentialBackoff(
		state.heldNoticeAttempts,
		wakeDoorbellAttentionRetryBase,
		wakeDoorbellAttentionRetryMax,
	))
}

// endHeldNotice starts the next hold with an immediate notice.
func (state *wakeDoorbellState) endHeldNotice() {
	state.heldNoticeAttempts = 0
	state.nextHeldNotice = time.Time{}
}

func (state *wakeDoorbellState) recordAttemptWithBase(
	now time.Time,
	base, maximum time.Duration,
) {
	// The interrupt path can attempt delivery before planHeld consumes a hold.
	// Once an attempt occurs, only the delivery retry deadline applies.
	state.holdUntil = time.Time{}
	state.holdSkip = nil
	state.attempts++
	state.additionAttemptFloor = now.Add(base)
	state.nextAttempt = now.Add(cappedExponentialBackoff(
		state.attempts,
		base,
		maximum,
	))
}

// supersedeUndrainedReRing keeps an earlier full addition deadline out of
// later re-ring edits. The addition, not the old delayed re-ring, now owns
// the schedule. Held additions do not call this and retain the pending delay.
func (state *wakeDoorbellState) supersedeUndrainedReRing() {
	state.reRingBase = time.Time{}
	state.reRingCohort = nil
}

func (state *wakeDoorbellState) pullForwardForAddition(now time.Time) {
	if state.additionAttemptFloor.IsZero() {
		return
	}
	state.supersedeUndrainedReRing()
	deadline := state.additionAttemptFloor
	if deadline.Before(now) {
		deadline = now
	}
	if state.nextAttempt.IsZero() || deadline.Before(state.nextAttempt) {
		state.nextAttempt = deadline
	}
}

func (state *wakeDoorbellState) planRecoveryAttention(
	now time.Time,
	current map[string]os.FileInfo,
) bool {
	if len(current) == 0 {
		if state.phase == wakeDoorbellRecoveryRequired &&
			state.recoveryAttentionUndelivered {
			return state.nextAttempt.IsZero() ||
				!now.Before(state.nextAttempt)
		}
		state.noteRecoveryInboxEmpty()
		return false
	}
	if state.phase != wakeDoorbellRecoveryRequired {
		return true
	}
	state.recoveryPending = true
	if !state.nextAttempt.IsZero() && now.Before(state.nextAttempt) {
		return false
	}
	return true
}

func (state *wakeDoorbellState) recordRecoveryRequired(
	now time.Time,
	current map[string]os.FileInfo,
) {
	if state.phase != wakeDoorbellRecoveryRequired {
		state.reset()
	}
	state.phase = wakeDoorbellRecoveryRequired
	state.cohort = snapshotWakeFileIdentities(current)
	state.recoveryPending = true
	state.recoveryAttentionUndelivered = true
	state.recordAttentionAttempt(now)
}

func (state *wakeDoorbellState) retainRecoveryRequired(now time.Time) {
	cohort := state.cohort
	state.reset()
	state.phase = wakeDoorbellRecoveryRequired
	state.cohort = cohort
	state.recoveryPending = true
	state.recoveryAttentionUndelivered = true
	state.recordAttentionAttempt(now)
}

func (state *wakeDoorbellState) recordRecoveryAttentionDelivered() {
	state.recoveryAttentionUndelivered = false
}

func (state *wakeDoorbellState) noteRecoveryInboxEmpty() {
	state.reset()
}

func (state *wakeDoorbellState) makeDue(now time.Time) {
	if state.phase != wakeDoorbellRetrying || len(state.cohort) == 0 {
		return
	}
	state.nextAttempt = now
}

func (state wakeDoorbellState) pendingInput() bool {
	return state.phase == wakeDoorbellRetrying
}

func (state wakeDoorbellState) parkedReminderAttempts() (uint, bool) {
	return state.reminderAttempts + state.parkedOffers, state.phase == wakeDoorbellParked
}

func (state *wakeDoorbellState) nextDeadline() (time.Time, bool) {
	switch state.phase {
	case wakeDoorbellRetrying:
		if !state.holdUntil.IsZero() {
			return state.holdUntil, true
		}
		return state.nextAttempt, !state.nextAttempt.IsZero()
	case wakeDoorbellParked:
		return state.nextParkedOffer, !state.nextParkedOffer.IsZero()
	case wakeDoorbellRecoveryRequired:
		return state.nextAttempt,
			state.recoveryPending && !state.nextAttempt.IsZero()
	default:
		return time.Time{}, false
	}
}

func (state *wakeDoorbellState) reset() {
	*state = wakeDoorbellState{}
}

func cappedExponentialBackoff(attempt uint, base, maximum time.Duration) time.Duration {
	delay := base
	if delay >= maximum {
		return maximum
	}
	for i := uint(1); i < attempt && delay < maximum; i++ {
		delay *= 2
		if delay >= maximum {
			return maximum
		}
	}
	return delay
}

func wakeCohortProgressed(
	cohort map[string]*wakeFileIdentity,
	current map[string]os.FileInfo,
) bool {
	for name, identity := range cohort {
		info, ok := current[name]
		if !ok {
			return true
		}
		if info == nil {
			continue
		}
		currentIdentity, known := captureWakeFileIdentity(info)
		if identity == nil {
			if known {
				return true
			}
			continue
		}
		if !known {
			continue
		}
		if *identity != currentIdentity {
			return true
		}
	}
	return false
}

func wakeCohortExpanded(
	cohort map[string]*wakeFileIdentity,
	current map[string]os.FileInfo,
) bool {
	for name := range current {
		if _, exists := cohort[name]; !exists {
			return true
		}
	}
	return false
}

// wakeCohortDrained reports whether a cohort member's name left the inbox.
func wakeCohortDrained(
	cohort map[string]*wakeFileIdentity,
	current map[string]os.FileInfo,
) bool {
	for name := range cohort {
		if _, ok := current[name]; !ok {
			return true
		}
	}
	return false
}

// wakeCohortReplacedInPlace reports whether a cohort member's name now refers
// to a provably different physical file. Unknown identities on either side
// stay conservative and report no replacement.
func wakeCohortReplacedInPlace(
	cohort map[string]*wakeFileIdentity,
	current map[string]os.FileInfo,
) bool {
	for name, identity := range cohort {
		info, ok := current[name]
		if !ok || info == nil || identity == nil {
			continue
		}
		currentIdentity, known := captureWakeFileIdentity(info)
		if !known {
			continue
		}
		if *identity != currentIdentity {
			return true
		}
	}
	return false
}
