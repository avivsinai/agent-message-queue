package dispatch

import (
	"slices"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// A delivered successor can prove the move even if the predecessor's builder
// finished before the replacement settlement arrived. Older todos have no
// predecessor field: their open pair or original settlement proves lineage.
func moveSuccessor(old, next *thread.Obligation) bool {
	if !thread.ValidSuccessor(old.Opener, next.Opener) {
		return false
	}
	pred, marked := next.Opener.Context[format.DispatchPredecessor]
	if marked && pred != old.Opener.ID {
		return false
	}
	if id, _ := thread.ReplacementID(old.Opener, old.ClosedBy); id != "" {
		return id == next.Opener.ID
	}
	return old.Open() || (marked && old.ClosedBy != nil)
}

func (o *operation) staleAssignment() error {
	if len(o.h.requests) == 0 {
		return exitcode.ActionRequiredError("no retained assignment for %s; expected %s; current opener: none", o.Item, o.Expect)
	}
	current := o.h.requests[len(o.h.requests)-1]
	if current.Opener.ID == o.Expect && current.Closed {
		return exitcode.ActionRequiredError("assignment %s for %s is already closed", o.Expect, o.Item)
	}
	return exitcode.ActionRequiredError("expected assignment %s for %s; current opener: %s", o.Expect, o.Item, current.Opener.ID)
}

// checkExpected runs under the item lock. A historical replay returns its
// original IDs without projecting obsolete state into the current tracker card.
func (o *operation) checkExpected() (historical bool, err error) {
	requests := o.h.requests
	for i, ob := range requests {
		if ob.Opener.ID != o.Expect {
			continue
		}
		latest := i == len(requests)-1
		if latest && ob.Open() {
			return false, nil
		}
		switch o.Action {
		case "move":
			if latest {
				break
			}
			next := requests[i+1]
			if next.Owner.Handle != o.To || !moveSuccessor(ob, next) {
				break
			}
			notice := o.h.notice(ob.Opener.ID, o.Actor, ob.Owner.Handle, "moved", "")
			if next.Requester.Handle != o.Actor {
				// The owner can complete an interrupted move and retry its own notice.
				if o.Actor != thread.HumanHandle || (notice == "" &&
					o.h.notice(ob.Opener.ID, "", ob.Owner.Handle, "moved", "") != "") {
					break
				}
			}
			if i+2 == len(requests) {
				return false, nil
			}
			if ob.ClosedBy != nil && notice != "" {
				o.Result.Opener, o.Result.Settlement, o.Result.Notice = next.Opener.ID, ob.ClosedBy.ID, notice
				o.Result.Assignee, o.Result.BusCommitted = next.Owner.Handle, true
				return true, nil
			}
		case "finish":
			if o.recordedFinish(ob) {
				return !latest, nil
			}
			// The builder may have closed the bus request before the tracker
			// was finished. finish still verifies the PR or the done disposition.
			if latest && ob.Closed && ob.ClosedBy != nil && ob.ClosedBy.From == ob.Owner.Handle &&
				(o.Disposition == "" || o.Disposition == "done") {
				return false, nil
			}
		}
		break
	}
	return false, o.staleAssignment()
}

// A finish replay belongs to the seat that recorded the disposition or merged
// PR. A builder's ordinary done reply cannot authorize this retry.
func (o *operation) recordedFinish(ob *thread.Obligation) bool {
	if o.Actor == ob.Owner.Handle {
		return false
	}
	for _, e := range o.h.messages {
		if e.From != o.Actor || e.FromProject != "" || e.ReplyProject != "" || e.ReplyTo != "" ||
			len(e.Refs) == 0 || e.Refs[len(e.Refs)-1] != ob.Opener.ID {
			continue
		}
		outcome, _ := e.Context[format.DispatchFinish].(string)
		if o.Disposition == "" {
			if !strings.HasPrefix(outcome, "gh-") || (o.PR != 0 && outcome != "gh-"+strconv.Itoa(o.PR)) {
				continue
			}
		} else if outcome != o.Disposition || e.Subject != o.Reason {
			continue
		}
		switch {
		case e.Kind == format.KindStatus && slices.Contains(e.Labels, "done") &&
			slices.Equal(e.To, []string{ob.Requester.Handle}) && (o.Disposition == "" ||
			(ob.Requester.Handle == thread.HumanHandle && thread.DispatchFinishRequester(o.h.requests, ob).Handle == o.Actor)):
			o.Result.Notice = e.ID
		case ob.ClosedBy != nil && ob.ClosedBy.ID == e.ID && e.Kind == format.KindDecision:
			o.Result.Settlement = e.ID
			if ob.Requester.Handle == thread.HumanHandle && o.Actor != thread.HumanHandle {
				o.Result.Notice = o.h.notice(ob.Opener.ID, o.Actor, thread.HumanHandle, "done", e.Subject)
			}
		default:
			continue
		}
		o.Result.Opener, o.Result.Assignee = ob.Opener.ID, ob.Owner.Handle
		o.Result.BusCommitted, o.Result.BusClosed = true, ob.Closed
		return true
	}
	return false
}
