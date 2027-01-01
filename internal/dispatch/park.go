package dispatch

import (
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func parkRequester(history []*thread.Obligation, item string) string {
	for i := len(history) - 1; i >= 0; i-- {
		obligation := history[i]
		ref, present, err := format.ParseTaskRef(obligation.Opener.Context)
		if !obligation.Open() || obligation.Opener.Kind != format.KindTodo || err != nil || !present || ref != item || obligation.Opener.Thread != format.DispatchThreadID(item) {
			continue
		}
		return thread.DispatchFinishRequester(history, obligation).Handle
	}
	return ""
}

func (o *operation) park() error {
	if o.card == nil {
		return exitcode.ActionRequiredError("%s has no tracker card to park", o.Item)
	}
	if o.card.Status != "in_progress" || o.card.Assignee == "" {
		return exitcode.ActionRequiredError("%s is not active work", o.Item)
	}
	requester := parkRequester(o.h.requests, o.Item)
	if o.Actor != o.card.Assignee && o.Actor != requester {
		return exitcode.UsageError("only holder %s or requester %s may park or resume %s", o.card.Assignee, requester, o.Item)
	}
	o.Result.Assignee = o.card.Assignee
	state := boardcontract.ReduceDispatchPark(o.h.events, o.Item)
	if state.Invalid && o.Resume {
		return exitcode.ActionRequiredError("%s has invalid park evidence; inspect %s", o.Item, o.Result.Thread)
	}
	if !o.Resume && state.Parked {
		if state.Reason != o.Reason {
			return exitcode.ActionRequiredError("%s is already parked for %q; resume it before a new wait", o.Item, state.Reason)
		}
		o.Result.Parked = true
		o.Result.ParkEvent = state.EventID
		o.Result.BusCommitted = true
		return nil
	}
	if o.Resume && !state.Parked {
		if state.EventID == "" || state.EndedAt.IsZero() {
			return exitcode.ActionRequiredError("%s is not parked", o.Item)
		}
		o.Result.ParkEvent = state.EventID
		o.Result.BusCommitted = true
		return nil
	}
	now := time.Now().UTC()
	reason := o.Reason
	started := now
	ended := ""
	body := "Parked: " + reason
	if o.Resume {
		reason = state.Reason
		started = state.Since
		ended = now.Format(time.RFC3339Nano)
		body = fmt.Sprintf("Resumed: %s (parked since %s)", reason, state.Since.Format(time.RFC3339Nano))
	}
	o.Result.Parked = !o.Resume
	err := o.send("park", Message{
		To: o.Actor, Kind: format.KindStatus, Subject: o.Item, Body: body,
		Label: "task:" + o.Item, Notify: format.NotifyPassive,
		Context: map[string]any{
			"event": format.DispatchParkEvent, "task": o.Item,
			"reason": reason, "started_at": started.Format(time.RFC3339Nano),
			"ended_at": ended,
		},
	}, &o.Result.ParkEvent)
	if err != nil {
		o.Result.FailedLeg = "park"
		return err
	}
	o.Result.BusCommitted = true
	return nil
}
