package board

// Every kind opts into an audience. In particular, a missing route must never
// turn a notice for a specific reviewer into mail to the configured leads.
type noticeRoute uint8

const (
	routeFloor noticeRoute = iota + 1
	routeLocalFloor
	routeIdleQueue
	routeFloorWithAffectedOwner
	routeFirstLead
	routeReview
	routeBuilderCI
	routeReadySeat
	routeSilentSeat
	routeIdleSeat
	routeRequester
	routeStackBuilder
	routeUnblockedBuilder
	routeNews
	routeFloorAndOwner
)

var noticeRoutes = map[ProblemKind]noticeRoute{
	ProblemSeatStalled:            routeFloorWithAffectedOwner,
	ProblemFleetStalled:           routeFloor,
	ProblemSeatAtLimit:            routeFloorWithAffectedOwner,
	ProblemAccountNearCap:         routeFloor,
	ProblemReadyNotBegun:          routeReadySeat,
	ProblemNotWorked:              routeFloorWithAffectedOwner,
	ProblemReplyOverdue:           routeFloor,
	ProblemInstructionOverdue:     routeFloor,
	ProblemPromiseOverdue:         routeFloor,
	ProblemNewsOverdue:            routeNews,
	ProblemBoardStale:             routeFloor,
	ProblemSourceFailed:           routeFloor,
	ProblemDecisionWithoutOptions: routeFloor,
	ProblemSeatWaitsOnDialog:      routeFloorWithAffectedOwner,
	ProblemDoorWithoutGo:          routeFloor,
	ProblemIdleSeatReadyWork:      routeIdleSeat,
	ProblemReadyQueueLow:          routeIdleQueue,
	ProblemPRReadyToMerge:         routeFloor,
	ProblemPRGreenNeedsApproval:   routeFloor,
	ProblemPRCIFailed:             routeBuilderCI,
	ProblemMergedPROpenBead:       routeFloor,
	ProblemMergedPRReviewOpen:     routeRequester,
	ProblemCardUnblocked:          routeUnblockedBuilder,
	ProblemStackBaseMerged:        routeStackBuilder,
	ProblemPRUnreviewed:           routeReview,
	ProblemPRReviewRounds:         routeFirstLead,
	ProblemSeatModelError:         routeLocalFloor,
	ProblemSeatSilentOnWork:       routeSilentSeat,
	ProblemSeatWakeDead:           routeFloorAndOwner,
	ProblemSeatOverWIP:            routeFloorWithAffectedOwner,
	ProblemBoardOverWIP:           routeFloor,
}

// Apply seat scope before registering the incident. Transition notices and
// re-reviews retain their own checks after registration for ledger retention.
func (r noticeRoute) acceptsSession(seat, observer string) bool {
	switch r {
	case routeFloorAndOwner, routeRequester:
		// An empty session here belongs only to the base observer.
		return seat == observer
	case routeLocalFloor, routeFloorWithAffectedOwner, routeReadySeat, routeSilentSeat, routeIdleSeat:
		return seat == "" || seat == observer
	default:
		return true
	}
}
