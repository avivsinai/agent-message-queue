package launch

import "github.com/avivsinai/agent-message-queue/internal/fsq"

// seatIntent is the journal payload for an unfinished seat recovery.
type seatIntent interface {
	validate(LaunchJournal) error
	unfinished(LaunchJournal, *fsq.DeliveryRoot) (reason, remedy string)
	settle(ReconcileRequest, LaunchJournal, ReconcileResult) ReconcileResult
}

func (j LaunchJournal) seatIntents() []seatIntent {
	var intents []seatIntent
	if j.GhosttySeat != nil {
		intents = append(intents, j.GhosttySeat)
	}
	if j.RexSeat != nil {
		intents = append(intents, j.RexSeat)
	}
	return intents
}

func (j LaunchJournal) seatIntent() seatIntent {
	if intents := j.seatIntents(); len(intents) > 0 {
		return intents[0]
	}
	return nil
}

// seatExecution is the execution ticket payload for a managed terminal seat.
type seatExecution interface {
	validate(ExecutionTicket) error
	// authorize restores the planned fields on a copy without mutating the stored payload.
	authorize(template *ExecutionTicket, incoming ExecutionTicket)
	setHolder(*HolderIdentity)
	execHolder() *HolderIdentity
	prepare(*fsq.DeliveryRoot, *Lease, *ExecutionTicket) error
}

func (t ExecutionTicket) seatExecutions() []seatExecution {
	var seats []seatExecution
	if t.GhosttySeat != nil {
		seats = append(seats, t.GhosttySeat)
	}
	if t.RexSeat != nil {
		seats = append(seats, t.RexSeat)
	}
	if t.CmuxSeat != nil {
		seats = append(seats, t.CmuxSeat)
	}
	return seats
}

func (t ExecutionTicket) seatExecution() seatExecution {
	if seats := t.seatExecutions(); len(seats) > 0 {
		return seats[0]
	}
	return nil
}

func seedSeatExecution(ticket *ExecutionTicket) {
	switch ticket.Backend {
	case LauncherGhostty:
		ticket.GhosttySeat = &ghosttyExecution{Layout: ticket.LaunchNonce}
	case LauncherRex:
		ticket.RexSeat = &rexExecution{Layout: ticket.LaunchNonce}
	case LauncherCMux:
		ticket.CmuxSeat = &cmuxExecution{Layout: ticket.LaunchNonce}
	}
}
