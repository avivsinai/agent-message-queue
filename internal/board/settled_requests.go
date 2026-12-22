package board

import (
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// SettledRequest is one tracker-resolved obligation and the caller's
// authority to close it. A nil Settlement is not executable by the caller.
type SettledRequest struct {
	Request    Request     `json:"request"`
	Reason     string      `json:"reason"`
	Settlement *Settlement `json:"settlement,omitempty"`
	NotYours   bool        `json:"not_yours,omitempty"`
}

// SettledRequests selects no request through inference: StaleResolved and
// Settlement already came from the same request projection as settle_command.
// An exact local participant is required, including an exact empty session
// for a base-root operator. A nil Settlement remains a non-executable preview.
func SettledRequests(view RequestView, me, session, callerRoot string, owedBy []string) []SettledRequest {
	resolvedCallerRoot, callerRootErr := canonicalRootPath(callerRoot)
	requests := slices.Concat(view.Recent, view.Older, view.Undated)
	slices.SortFunc(requests, func(a, b Request) int {
		at, aok := messageTime(a.Message)
		bt, bok := messageTime(b.Message)
		switch {
		case aok && bok && !at.Equal(bt):
			if at.Before(bt) {
				return -1
			}
			return 1
		case aok != bok:
			if aok {
				return -1
			}
			return 1
		default:
			return compareStrings(a.Message.Key, b.Message.Key)
		}
	})
	selected := []SettledRequest{}
	for _, request := range requests {
		if !request.StaleResolved {
			continue
		}
		mine := false
		filterMatch := len(owedBy) == 0
		for _, participant := range request.SettleBy {
			if participant.Project == "" && participant.Session == session && participant.Handle == me {
				mine = true
			}
			filterMatch = filterMatch || participantContains(participant, owedBy)
		}
		if !filterMatch {
			continue
		}
		if mine && request.Settlement != nil && (callerRootErr != nil || request.Settlement.Root != resolvedCallerRoot) {
			mine = false
		}
		if !mine && request.Message.Kind == format.KindReviewRequest && request.Settlement != nil &&
			request.Settlement.Requester != "" && request.Settlement.Requester == me && callerRootErr == nil &&
			request.Settlement.Root == resolvedCallerRoot &&
			request.Message.FromProject == "" && request.Message.ReplyProject == "" &&
			len(request.Message.To) == 1 && request.Message.To[0] == request.Settlement.OwedBy {
			settlementSession := request.Settlement.Session
			if len(request.Message.Copies) == 1 {
				settlementSession = request.Message.Copies[0].Session
			}
			if settlementSession == session {
				mine = true
			}
		}
		var settlement *Settlement
		reason := request.SettleReason
		if request.Settlement != nil {
			settled := *request.Settlement
			if len(request.Message.Copies) == 1 {
				settled.Session = request.Message.Copies[0].Session
			}
			settlement = &settled
		}
		selected = append(selected, SettledRequest{Request: request, Reason: reason, Settlement: settlement, NotYours: !mine})
	}
	return selected
}

func participantContains(p Participant, handles []string) bool {
	return len(handles) == 0 || slices.Contains(handles, p.Handle)
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}
