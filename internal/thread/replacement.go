package thread

import (
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// SupersededBy links a settlement to the successor request in its queue root.
const SupersededBy = "superseded_by"

// ValidSuccessor checks the opener and successor as observed in one root.
func ValidSuccessor(opener, successor *Entry) bool {
	return opener != nil && successor != nil && opener.ID != successor.ID &&
		OpensObligation(opener.Kind, opener.Labels) && OpensObligation(successor.Kind, successor.Labels) &&
		!opener.RawTime.IsZero() && successor.RawTime.After(opener.RawTime) &&
		len(opener.Occurrences) > 0 && len(successor.Occurrences) > 0 &&
		validSuccessorSender(opener, successor)
}

func validSuccessorSender(opener, successor *Entry) bool {
	orig, next := requesterOf(opener), senderOf(successor)
	if opener.requesterHandle() == successor.From && orig == next {
		return true
	}
	return orig.Project == "" && next.Project == "" &&
		orig.Session == next.Session &&
		successor.From == HumanHandle && next.Handle == HumanHandle
}

// ReplacementID returns the successor named by a direct settlement from the
// requester or the project owner. Callers resolve that ID in the opener's root.
func ReplacementID(opener, marker *Entry) (string, string) {
	if opener == nil || marker == nil || marker.Kind != format.KindDecision || marker.ContextError != "" ||
		!slices.Contains(marker.Labels, SettledThrough) || marker.Thread != opener.Thread ||
		len(marker.Refs) == 0 || marker.Refs[len(marker.Refs)-1] != opener.ID ||
		len(opener.Occurrences) == 0 || len(marker.Occurrences) == 0 {
		return "", ""
	}
	id, _ := marker.Context[SupersededBy].(string)
	reason, _ := marker.Context["settlement_reason"].(string)
	if id == "" || strings.TrimSpace(reason) == "" || !slices.ContainsFunc(marker.To, func(h string) bool { return slices.Contains(opener.To, h) }) {
		return "", ""
	}
	requester, from := requesterOf(opener), senderOf(marker)
	if from != requester {
		w, ok := OwnerWithdrawalFrom(marker)
		if !ok || requester.Project != "" || w.Requester != requester.Handle || requester.Session != from.Session {
			return "", ""
		}
	}
	return id, reason
}
