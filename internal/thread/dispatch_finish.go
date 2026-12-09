package thread

import (
	"slices"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// DispatchFinishRequester follows owner moves within one local work item.
// An explicit reopen has no predecessor. Predecessor-free older moves have
// a settlement from the human owner naming the delivered successor instead.
func DispatchFinishRequester(history []*Obligation, target *Obligation) Participant {
	current := target
	if current.Requester.Handle != HumanHandle {
		return current.Requester
	}
	item, ok, err := format.ParseTaskRef(target.Opener.Context)
	if !ok || err != nil || target.Opener.Thread != format.DispatchThreadID(item) {
		return current.Requester
	}
	for i := slices.Index(history, target) - 1; i >= 0 && current.Requester.Handle == HumanHandle; i-- {
		old := history[i]
		if old.Opener.Kind != format.KindTodo || old.Requester.Session != current.Requester.Session {
			continue
		}
		if !ownerMovePredecessor(old, current, item) {
			break
		}
		current = old
	}
	return current.Requester
}

func ownerMovePredecessor(old, next *Obligation, item string) bool {
	if !old.Closed || old.Requester.Project != "" || next.Requester.Project != "" ||
		old.Owner.Project != "" || next.Owner.Project != "" ||
		old.Owner.Session != next.Requester.Session || next.Owner.Session != next.Requester.Session ||
		old.Opener.Thread != next.Opener.Thread || old.Opener.ContextError != "" || next.Opener.ContextError != "" ||
		old.Opener.Context[format.TaskRefKey] != item || next.Opener.Kind != format.KindTodo ||
		len(old.Opener.To) != 1 || len(next.Opener.To) != 1 || !ValidSuccessor(old.Opener, next.Opener) {
		return false
	}
	successor, _ := ReplacementID(old.Opener, old.ClosedBy)
	if predecessor, marked := next.Opener.Context[format.DispatchPredecessor]; marked {
		return predecessor == old.Opener.ID && (successor == "" || successor == next.Opener.ID)
	}
	return successor == next.Opener.ID && senderOf(old.ClosedBy) == next.Requester
}

// A finish by the original requester closes only the explicitly addressed
// successor. It grants no other requester role, including settle-through.
func (red *Reduction) originalRequesterFinishes(ob *Obligation, rec *record) bool {
	msg := rec.entry
	outcome, _ := msg.Context[format.DispatchFinish].(string)
	if outcome == "" || msg.ContextError != "" || msg.Kind != format.KindDecision ||
		rec.parent.entry.ID != ob.Opener.ID || msg.Thread != ob.Opener.Thread ||
		ob.Requester.Handle != HumanHandle || rec.sender.Project != "" || rec.sender.Session != ob.Requester.Session ||
		msg.FromProject != "" || msg.ReplyProject != "" || msg.ReplyTo != "" ||
		!slices.Equal(msg.To, []string{ob.Owner.Handle}) ||
		len(msg.Labels) != 1 {
		return false
	}
	label := "done"
	switch outcome {
	case "wontfix", "withdrawn":
		label = "withdrawn"
	case "done":
	default:
		n, err := strconv.Atoi(strings.TrimPrefix(outcome, "gh-"))
		if err != nil || n <= 0 || outcome != "gh-"+strconv.Itoa(n) {
			return false
		}
	}
	return msg.Labels[0] == label && DispatchFinishRequester(red.byThread[msg.Thread], ob) == rec.sender
}
