package boardcontract

// Factory-only dispatch message context keys shared between dispatch and the board.
const (
	// DispatchForceWIP records why the requester assigned over a work limit.
	DispatchForceWIP    = "force_wip"
	DispatchMoveReason  = "move_reason"
	DispatchPullRequest = "dispatch_pr"
)
