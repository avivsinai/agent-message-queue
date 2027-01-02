package launch

import (
	"fmt"
	"reflect"
)

// applySettlingAbsentDurableSteps commits the backend-independent recovery
// order after the target is confirmed absent and the surviving layout is exact.
func applySettlingAbsentDurableSteps(req SeatReplaceRequest, lease *Lease, journal LaunchJournal, r SeatReplaceResult, backend string) SeatReplaceResult {
	op := journal.SeatOp
	settlement := op.Settlement

	// Idempotently restore PriorConversation.
	if err := restoreConversationSnapshot(req.Root, lease, op.Handle, op.SeatNonce, op.PriorConversation); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_settling_conv_restored"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Idempotently unlink staged SeatNonce ticket OR retire untouched PriorTicket.
	curTicket, hasTicket, tErr := loadOptionalExecutionTicket(req.Root, op.Handle)
	if tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	}
	if hasTicket {
		if stagedSeatTicketPending(curTicket, op.SeatNonce) || op.abandonConsented() && FailedSeatTicketAbandonable(curTicket, op.SeatNonce) {
			if err := unlinkAbandonableSeatTicket(req.Root, lease, op.Handle, op.SeatNonce, op.abandonConsented()); err != nil {
				r.refuse("seat_rollback_conflict", err.Error())
				return r
			}
		} else if op.PriorTicket != nil && reflect.DeepEqual(curTicket, *op.PriorTicket) {
			if _, err := RetireRemovedSeatTicket(req.Root, lease, op.Handle, op.PriorTicket); err != nil {
				r.refuse("seat_rollback_conflict", err.Error())
				return r
			}
		} else {
			r.refuse("seat_rollback_conflict", fmt.Sprintf("execution ticket for %s is neither staged pending nor exact prior snapshot", op.Handle))
			return r
		}
	}

	// Idempotently publish SettledBinding or unlink binding.json (sole seat).
	curBinding, hasBinding, bErr := loadOptionalBinding(req.Root)
	if bErr != nil {
		r.refuse("binding_unreadable", bErr.Error())
		return r
	}
	if settlement.BindingAbsent {
		if hasBinding {
			if !reflect.DeepEqual(curBinding, op.Baseline) {
				r.refuse("binding_changed", "binding changed before sole-seat unlink")
				return r
			}
			if err := unlinkBindingUnderLease(req.Root, lease); err != nil {
				r.refuse("binding_remove_failed", err.Error())
				return r
			}
		}
		r.Binding = "absent"
		r.Generation = ""
	} else {
		if !hasBinding {
			r.refuse("binding_changed", "binding disappeared before sibling settlement")
			return r
		}
		if !reflect.DeepEqual(curBinding, *settlement.SettledBinding) {
			if !reflect.DeepEqual(curBinding, op.Baseline) {
				r.refuse("binding_changed", "binding changed before sibling settlement")
				return r
			}
			if err := WriteBinding(req.Root, lease, *settlement.SettledBinding); err != nil {
				r.refuse("binding_write_failed", err.Error())
				return r
			}
		}
		r.Binding = "updated"
		r.Generation = op.TargetRevision
	}
	if err := callCrashHook(req.CrashHook, "seat_settling_binding_done"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Clear journal and report disposition outcome.
	if err := ClearJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_clear_failed", err.Error())
		return r
	}
	if settlement.Disposition == SeatSettlementAbandon {
		r.Outcome = "abandoned_failed"
		r.Reason = "abandoned_failed"
		r.ExitCode = 0
		r.ActionRequired = false
		r.Remedy = nil
		return r
	}
	r.refuse("seat_replace_settled_absent",
		fmt.Sprintf("absent %s seat %s was settled cleanly and binding was updated; run amq launch to recreate or remove it from .amq/launch.json", backend, op.Handle))
	return r
}
