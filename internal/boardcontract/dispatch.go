package boardcontract

// Factory-only dispatch message context keys shared between dispatch and the board.
const (
	DispatchMoveReason     = "move_reason"
	DispatchPullRequest    = "dispatch_pr"
	DispatchForceWIPReason = "force_wip_reason"
)
