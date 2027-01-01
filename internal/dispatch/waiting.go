package dispatch

import (
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type workWaitState struct {
	parked          bool
	handedOver      bool
	repair          bool
	invalid         bool
	handoffRequired bool
}

func (s workWaitState) openBuild() bool { return s.repair || !s.parked }
func (s workWaitState) held() bool {
	return s.repair || s.invalid || (!s.parked && !s.handedOver)
}
func (s workWaitState) released() bool { return !s.held() }

// workWaiting uses the same pure evidence reduction as the planner. Closing a
// review without a verdict does not revoke a current exact-head handover.
func workWaiting(entries []thread.Entry, item, worker string) workWaitState {
	park := boardcontract.ReduceDispatchPark(entries, item)
	state := workWaitState{parked: park.Parked, invalid: park.Invalid}
	handover := boardcontract.ReduceReviewHandover(entries, item)
	if handover.Holder == worker {
		state.handedOver = handover.HandedOver
		state.repair = handover.Repair
		state.invalid = state.invalid || handover.Invalid
	}
	if !handover.HandedOver && !handover.Repair && !handover.Invalid && handover.LatestRequestFrom == worker {
		state.handoffRequired = true
	}
	return state
}
