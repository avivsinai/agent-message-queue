package board

import (
	"slices"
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
// Each owner's exact participant identity is preserved in Request.SettleBy.
func SettledRequests(view RequestView, me, session string, owedBy []string) []SettledRequest {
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
			if participant.Handle == me && (session == "" || participant.Session == session) {
				mine = true
			}
			filterMatch = filterMatch || participant.contains(owedBy)
		}
		if !filterMatch {
			continue
		}
		var settlement *Settlement
		reason := ""
		if request.Settlement != nil {
			settled := *request.Settlement
			if len(request.Message.Copies) == 1 {
				settled.Session = request.Message.Copies[0].Session
			}
			settlement = &settled
			reason = settled.Reason
		}
		selected = append(selected, SettledRequest{Request: request, Reason: reason, Settlement: settlement, NotYours: !mine})
	}
	return selected
}

func (p Participant) contains(handles []string) bool {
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
