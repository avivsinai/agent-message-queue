package launch

import "fmt"

// verifySeatExecutionProcessStale checks the launch wrapper's final process
// record when a terminal has already disappeared. The wrapper execs its target,
// so this holder can be the only remaining proof that the seat still runs.
func verifySeatExecutionProcessStale(ticket *ExecutionTicket, handle string, stop bool, r *SeatReplaceResult) bool {
	if ticket == nil || ticket.ExecutionProcess == nil {
		return true
	}
	state, why := InspectHolder(*ticket.ExecutionProcess)
	switch state {
	case LeaseStale:
		return true
	case LeaseValid:
		reason := "seat_live_or_unverified"
		if stop {
			reason = StopLiveSeatReason(ticket.Provider)
		}
		r.Target.StopSeam = "none"
		r.Target.StopState = "still_running"
		r.refuse(reason, fmt.Sprintf("seat %s process is still live (%s); exit it gracefully before removing or replacing it", handle, why))
	default:
		r.Target.StopState = "unknown"
		r.refuse("seat_ownership_unverified", fmt.Sprintf("seat %s process state could not be verified (%s)", handle, why))
	}
	return false
}
