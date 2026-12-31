package dispatch

import (
	"fmt"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// finishRouted settles an assignment queued to a host-qualified recipient.
// The original requester and user retain finish authority; another seat with
// verified merge evidence can only notify the requester.
func (o *operation) finishRouted(current *routedAssignment, landed *DispatchPR) error {
	if landed != nil {
		return exitcode.UsageError("land is not supported for a remote host assignment; merge through the reviewed PR flow, then dispatch finish")
	}
	if len(current.opener.To) != 1 {
		return exitcode.ActionRequiredError("remote assignment %s has no single recipient", current.opener.ID)
	}
	seat, requester := current.opener.To[0], current.opener.From
	if requester == "" {
		return exitcode.ActionRequiredError("remote assignment %s has no requester", current.opener.ID)
	}
	if o.Actor == seat {
		return exitcode.UsageError("assignees cannot finish their own item")
	}
	authorized := o.Actor == requester || o.Actor == thread.HumanHandle
	if o.Preflight != nil {
		recipient := requester
		if authorized {
			recipient = seat
		}
		if err := o.Preflight(recipient); err != nil {
			return err
		}
	}
	if o.Disposition != "" && !authorized {
		return exitcode.UsageError("a disposition requires the original requester or user")
	}
	var pr DispatchPR
	var err error
	if o.Disposition == "" || o.PR != 0 {
		pr, err = o.assignmentPR(requester)
		if err != nil {
			return err
		}
	}
	if o.Disposition == "" {
		if pr.Number == 0 || pr.State != "MERGED" || !format.IsValidCommitOID(pr.Commit) || pr.MergedAt.IsZero() {
			return fmt.Errorf("finish requires a verified merged PR and merge commit")
		}
		if current.opener.RawTime.IsZero() {
			return exitcode.ActionRequiredError("current assignment has no valid opener time")
		}
		if pr.MergedAt.Before(current.opener.RawTime.Truncate(time.Second)) {
			return exitcode.ActionRequiredError("PR #%d merged before the current assignment opened; new work is required", pr.Number)
		}
		o.Reason = fmt.Sprintf("Merged %s#%d at %s", pr.Repo, pr.Number, pr.Commit)
	} else if o.PR != 0 && (pr.Number != o.PR || pr.Repo == "") {
		return fmt.Errorf("withdrawn PR identity is incomplete")
	} else if o.PR != 0 && pr.State == "MERGED" {
		return fmt.Errorf("cannot withdraw merged PR #%d", pr.Number)
	}
	o.Result.Opener = current.opener.ID
	o.Result.Assignee = seat
	o.Result.BusClosed = current.closed
	o.Result.Routed = true
	if current.closed {
		o.Result.BusCommitted = true
		if current.closedBy != nil {
			o.Result.Settlement = current.closedBy.ID
		}
		return nil
	}
	outcome := o.Disposition
	if outcome == "" {
		outcome = fmt.Sprintf("gh-%d", pr.Number)
	}
	m := Message{To: seat, Kind: format.KindDecision, Subject: o.Reason, Body: o.Reason, Ref: current.opener.ID, Label: "done", Notify: format.NotifyPassive,
		Context: map[string]any{format.DispatchFinish: outcome}}
	if o.PR != 0 {
		m.Context[boardcontract.DispatchPullRequest] = strings.ToLower(fmt.Sprintf("%s#%d", pr.Repo, pr.Number))
	}
	if !authorized {
		m.Kind = format.KindStatus
		m.To = requester
		m.Notify = format.NotifyWake
		o.Result.Notice = o.h.notice(m.Ref, "", requester, m.Label, m.Subject)
		if o.Result.Notice != "" {
			o.Result.BusCommitted = true
			return nil
		}
		return o.send("completion_notice", m, &o.Result.Notice)
	}
	if o.Disposition == "withdrawn" || o.Disposition == "wontfix" {
		m.Label = "withdrawn"
	}
	if o.Actor == thread.HumanHandle && o.Actor != requester {
		m.Label = thread.SettledThrough
		m.Context[thread.SettledForContextKey] = requester
		m.Context["settlement_reason"] = o.Reason
	}
	err = o.send("settle", m, &o.Result.Settlement)
	o.Result.BusClosed = o.Result.Settlement != ""
	return err
}
