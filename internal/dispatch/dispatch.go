// Package dispatch coordinates local assignments using the item's retained AMQ thread.
package dispatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type Request struct {
	Action, Item, Actor, To   string
	Subject, Body             string
	Reason, Disposition, Head string
	PullLead                  string
	Expect                    string
	Reopen                    bool
	Resume                    bool
	PR                        int
	Root                      thread.ScanRoot
	BaseRoot                  string
	Follow                    *FollowRequest
}

type Message struct {
	To, Kind, Ref string
	Subject, Body string
	Label, Notify string
	Context       map[string]any
}

type Result struct {
	Landing           *LandingResult `json:"landing,omitempty"`
	Item              string         `json:"task_ref"`
	Thread            string         `json:"thread"`
	Tracker           string         `json:"tracker"`
	Opener            string         `json:"opener_id,omitempty"`
	Settlement        string         `json:"settle_id,omitempty"`
	Notice            string         `json:"notice_id,omitempty"`
	BusClosed         bool           `json:"bus_closed"`
	BusCommitted      bool           `json:"bus_committed"`
	Routed            bool           `json:"routed,omitempty"`
	FailedLeg         string         `json:"failed_leg,omitempty"`
	Error             string         `json:"error,omitempty"`
	TrackerError      string         `json:"tracker_error,omitempty"`
	Assignee          string         `json:"assignee,omitempty"`
	Parked            bool           `json:"parked,omitempty"`
	ParkEvent         string         `json:"park_event_id,omitempty"`
	Priority          *int           `json:"priority,omitempty"`
	EstimatedMinutes  *int           `json:"estimated_minutes,omitempty"`
	PlanMove          *plan.Move     `json:"plan_move,omitempty"`
	PlanFallback      string         `json:"plan_fallback,omitempty"`
	PlanBudgetUnknown []string       `json:"plan_budget_unknown,omitempty"`
}

// MarshalJSON keeps non-Beads envelopes unchanged while emitting an explicit
// null estimate for a Beads assignment whose card has no estimate.
func (r Result) MarshalJSON() ([]byte, error) {
	type resultJSON Result
	if r.Priority == nil || r.EstimatedMinutes != nil {
		return json.Marshal(resultJSON(r))
	}
	return json.Marshal(struct {
		resultJSON
		EstimatedMinutes *int `json:"estimated_minutes"`
	}{resultJSON: resultJSON(r)})
}

type Card struct {
	ID, Title, Description string
	Status, Assignee       string
	Priority               int      `json:"priority"`
	EstimatedMinutes       *int     `json:"estimated_minutes,omitempty"`
	Labels                 []string `json:"labels,omitempty"`
	ExternalRef            string   `json:"external_ref"`
	IssueType              string   `json:"issue_type"`
	Dependencies           []struct {
		DependsOnID string `json:"depends_on_id"`
		Type        string `json:"type"`
	} `json:"dependencies"`
	OpenBlockers   []string `json:"-"`
	excludedReason string
}
type Tracker interface {
	Resolve(item string) (*Card, error)
	Assign(id, status, assignee, seat string) error
	Move(id, status, assignee, to string) error
	Close(id, reason string) error
}

type Services struct {
	claimPull    func() (bool, error)
	resumePull   bool
	CheckLanding func(DispatchPR) error
	Merge        func(DispatchPR) error
	Sync         func(DispatchPR) error
	Tracker      Tracker
	PullRequest  func(item, externalRef string, number int) (DispatchPR, error)
	Preflight    func(recipients ...string) error
	Send         func(threadID string, msg Message) (string, error)
	RepairClocks func(opener thread.Entry) error
}

type routedAssignment struct {
	opener   *thread.Entry
	closed   bool
	closedBy *thread.Entry
}

type history struct {
	requests []*thread.Obligation
	routed   []*routedAssignment
	messages []thread.Entry
	reviews  []thread.Entry
	// events holds this item's typed task events from every thread.
	events []thread.Entry
}

func loadHistory(root thread.ScanRoot, threadID, item string) (history, error) {
	roots := []thread.ScanRoot{root}
	scan, err := thread.CollectAll(roots, time.Time{}, nil, nil)
	if err != nil {
		return history{}, err
	}
	var h history
	for _, e := range scan.Entries {
		if e.Kind == format.KindReviewRequest || e.Kind == format.KindReviewResponse {
			h.reviews = append(h.reviews, e)
		}
		if e.Thread == threadID {
			h.messages = append(h.messages, e)
		}
	}
	h.events = taskEvents(scan.Entries, item)
	red := thread.ReduceObligations(roots, h.messages, time.Time{}, nil)
	for _, ob := range red.Obligations {
		if ob.Opener.Kind != format.KindTodo {
			continue
		}
		ref, ok, err := format.ParseTaskRef(ob.Opener.Context)
		foreign := err == nil && ob.Opener.ContextError == "" && (!ok || ref != item)
		if ob.Closed && foreign {
			continue
		}
		if foreign && ob.Open() {
			return h, exitcode.ActionRequiredError("conflicting request %s in reserved thread %s; requester %s closes it with amq reply --me %s --id %s --kind status --labels closed --notify %s --body '<reason>'", ob.Opener.ID, threadID, ob.Requester.Handle, ob.Requester.Handle, ob.Opener.ID, format.NotifyWake)
		}
		if err != nil || !ok || ref != item || ob.Opener.ContextError != "" || len(ob.Opener.To) != 1 ||
			ob.Owner.Session != root.Session || ob.Owner.Project != "" || ob.Requester.Session != root.Session || ob.Requester.Project != "" {
			return h, exitcode.ActionRequiredError("conflicting request %s in reserved thread %s", ob.Opener.ID, threadID)
		}
		h.requests = append(h.requests, ob)
	}
	slices.SortFunc(h.requests, func(a, b *thread.Obligation) int {
		if c := a.Opener.RawTime.Compare(b.Opener.RawTime); c != 0 {
			return c
		}
		return strings.Compare(a.Opener.ID, b.Opener.ID)
	})
	messagesByID := make(map[string]*thread.Entry, len(h.messages))
	for i := range h.messages {
		messagesByID[h.messages[i].ID] = &h.messages[i]
	}
	for i := range red.OutboundOpeners {
		routed := &red.OutboundOpeners[i]
		opener := messagesByID[routed.ID]
		if opener == nil || opener.Kind != format.KindTodo || len(opener.To) != 1 || !strings.Contains(opener.To[0], "/") {
			continue
		}
		ref, ok, err := format.ParseTaskRef(opener.Context)
		foreign := err == nil && opener.ContextError == "" && (!ok || ref != item)
		if routed.Closed && foreign {
			continue
		}
		if foreign && !routed.Closed {
			return h, exitcode.ActionRequiredError("conflicting routed request %s in reserved thread %s", opener.ID, threadID)
		}
		if err != nil || !ok || ref != item || opener.ContextError != "" || routed.Session != root.Session {
			return h, exitcode.ActionRequiredError("conflicting routed request %s in reserved thread %s", opener.ID, threadID)
		}
		h.routed = append(h.routed, &routedAssignment{opener: opener, closed: routed.Closed, closedBy: routed.ClosedBy})
	}
	slices.SortFunc(h.routed, func(a, b *routedAssignment) int {
		if c := a.opener.RawTime.Compare(b.opener.RawTime); c != 0 {
			return c
		}
		return strings.Compare(a.opener.ID, b.opener.ID)
	})
	return h, nil
}

// notice finds a direct local status for this leg, including drained inbox copies.
func (h history) notice(ref, from, to, label, subject string) string {
	for _, e := range h.messages {
		if e.Kind != format.KindStatus || e.ReplyProject != "" || e.ReplyTo != "" || !slices.Equal(e.To, []string{to}) {
			continue
		}
		if (from == "" || from == e.From) && (subject == "" || subject == e.Subject) &&
			len(e.Refs) > 0 && e.Refs[len(e.Refs)-1] == ref && slices.Contains(e.Labels, label) {
			return e.ID
		}
	}
	return ""
}

func originalBody(e *thread.Entry) (string, error) {
	for _, copy := range e.Occurrences {
		m, err := format.ReadMessageFile(copy.Path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if m.Header.ID != e.ID {
			return "", fmt.Errorf("request changed at %s", copy.Path)
		}
		return m.Body, nil
	}
	return "", fmt.Errorf("original brief for %s is unavailable", e.ID)
}

type operation struct {
	Request
	Services
	Result              *Result
	h                   history
	card                *Card
	completedMoveReplay bool
	moveFrom            string
}

// ValidateAssignmentTarget refuses a requester-assignee identity collision before any bus or tracker operation.
func ValidateAssignmentTarget(r Request) error {
	if (r.Action != "assign" && r.Action != "move") || r.PullLead != "" || r.To == "" || r.Actor != r.To {
		return nil
	}
	refusal := "a seat cannot assign an item to itself, because an assignee cannot finish its own item; another seat must be the requester"
	if r.Action == "move" {
		refusal += fmt.Sprintf("; user runs the move, or the requester runs amq dispatch finish %s --disposition withdrawn --reason ... and another seat runs amq dispatch assign %s --to <seat> --reopen", r.Item, r.Item)
	}
	return exitcode.UsageError("%s", refusal)
}

func Run(r Request, fs *fsq.DeliveryRoot, svc Services) (Result, error) {
	result := Result{Item: r.Item, Thread: format.DispatchThreadID(r.Item), Tracker: "none", Routed: strings.Contains(r.To, "/")}
	if err := ValidateAssignmentTarget(r); err != nil {
		result.Error = err.Error()
		return result, err
	}
	key := strings.TrimPrefix(result.Thread, "work/")
	f, err := fs.OpenLockFile(filepath.Join("extensions", "dispatch"), key+".lock", 0600)
	if err != nil {
		return result, err
	}
	defer func() { _ = f.Close() }()
	err = fsq.WithExclusiveFileLock(f, func() error {
		if err := fs.VerifyBase(); err != nil {
			return err
		}
		h, err := loadHistory(r.Root, result.Thread, r.Item)
		if err != nil {
			return err
		}
		o := operation{Request: r, Services: svc, Result: &result, h: h}
		if svc.Tracker != nil {
			o.card, err = svc.Tracker.Resolve(r.Item)
			if err != nil {
				return err
			}
			if o.card != nil && (r.Action == "assign" || r.Action == "next") {
				o.Result.Priority = &o.card.Priority
				o.Result.EstimatedMinutes = o.card.EstimatedMinutes
			}
			if o.card != nil {
				result.Tracker = "beads"
			}
		}
		if r.Expect != "" {
			replayed, err := o.checkExpected()
			if replayed || err != nil {
				return err
			}
		}
		switch r.Action {
		case "next":
			return o.recordPull()
		case "assign":
			err = o.assign()
		case "move":
			err = o.move()
		case "park":
			err = o.park()
		case "finish":
			err = o.finish(nil)
		case "land":
			err = o.land()
		default:
			return exitcode.UsageError("unknown dispatch action %q", r.Action)
		}
		if r.Action == "park" || err != nil || o.card == nil {
			return err
		}
		if err := fs.VerifyBase(); err != nil {
			return err
		}
		if r.Action == "finish" || r.Action == "land" {
			if o.card.Status != "closed" {
				reason := o.Reason
				if o.Disposition != "" {
					reason = o.Disposition + ": " + reason
				}
				reason = fmt.Sprintf("%s (finished by %s; AMQ request %s)", reason, o.Actor, result.Opener)
				err = svc.Tracker.Close(o.card.ID, reason)
			}
		} else if o.moveFrom != "" {
			if o.card.Assignee != "" && o.card.Assignee != o.moveFrom && o.card.Assignee != r.To {
				err = exitcode.ActionRequiredError("card %s is held by %s, neither predecessor %s nor target %s; leave its assignment unchanged", o.Item, o.card.Assignee, o.moveFrom, r.To)
			} else if (!o.completedMoveReplay || o.card.Status != "closed") && (o.card.Assignee != r.To || o.card.Status != "in_progress") {
				err = svc.Tracker.Move(o.card.ID, o.card.Status, o.card.Assignee, r.To)
			}
		} else if o.card.Assignee != r.To || o.card.Status != "in_progress" {
			err = svc.Tracker.Assign(o.card.ID, o.card.Status, o.card.Assignee, r.To)
		}
		if err != nil {
			result.FailedLeg = "tracker"
			result.TrackerError = err.Error()
		}
		return err
	})
	if err == nil && result.Landing != nil {
		result.Landing.Finished = true
	}
	if err != nil {
		result.Error = err.Error()
	}
	return result, err
}

func (o *operation) send(leg string, m Message, target *string) error {
	id, err := o.Send(o.Result.Thread, m)
	if err != nil {
		o.Result.FailedLeg = leg
	}
	if id != "" {
		*target = id
		o.Result.BusCommitted = true
	}
	return err
}

func (o *operation) todo(predecessor string) error {
	if _, _, err := format.ParseTaskRef(map[string]any{format.TaskRefKey: o.Item}); err != nil {
		return exitcode.UsageError("%v", err)
	}
	if strings.TrimSpace(o.Body) == "" {
		return exitcode.UsageError("dispatch requires a non-empty brief; supply --body")
	}
	trailer := "Bead: " + o.Item
	body := strings.TrimRight(o.Body, "\n")
	if body != trailer && !strings.HasSuffix(body, "\n"+trailer) {
		o.Body = body + "\n\n" + trailer + "\n"
	}
	if o.Subject == "" {
		o.Subject = o.Item
	}
	ctx := map[string]any{format.TaskRefKey: o.Item}
	if o.PullLead != "" {
		ctx[format.DispatchPullRequester] = o.PullLead
	}
	if predecessor != "" {
		ctx[format.DispatchPredecessor] = predecessor
		ctx[boardcontract.DispatchMoveReason] = o.Reason
	}
	o.Result.Assignee = o.To
	return o.send("todo", Message{
		Kind: format.KindTodo, To: o.To, Subject: o.Subject, Body: o.Body,
		Label: "task:" + o.Item, Context: ctx,
	}, &o.Result.Opener)
}

func (o *operation) assign() error {
	var existing *thread.Obligation
	var routed *routedAssignment
	open := 0
	for _, ob := range o.h.requests {
		if !ob.Open() {
			continue
		}
		open++
		existing = ob
	}
	for _, candidate := range o.h.routed {
		if candidate.closed {
			continue
		}
		open++
		routed = candidate
	}
	if open > 1 {
		return exitcode.ActionRequiredError("multiple open assignments; inspect %s", o.Result.Thread)
	}
	if existing != nil && existing.Owner.Handle != o.To {
		return exitcode.UsageError("already assigned to %s; use dispatch move", existing.Owner.Handle)
	}
	if routed != nil {
		if !slices.Contains(routed.opener.To, o.To) {
			return exitcode.UsageError("already assigned to %s; finish or withdraw the remote assignment before reopening it", strings.Join(routed.opener.To, ","))
		}
		o.Result.Opener = routed.opener.ID
		o.Result.Assignee = o.To
		o.Result.BusCommitted = true
		if o.RepairClocks != nil {
			if err := o.RepairClocks(*routed.opener); err != nil {
				o.Result.FailedLeg = "clocks"
				return err
			}
		}
		return nil
	}
	if existing != nil {
		o.Result.Opener = existing.Opener.ID
		o.Result.Assignee = o.To
		o.Result.BusCommitted = true
		return nil
	}
	if !o.Reopen && len(o.h.requests)+len(o.h.routed) != 0 {
		last := ""
		if len(o.h.requests) != 0 {
			last = o.h.requests[len(o.h.requests)-1].Opener.ID
		}
		if len(o.h.routed) != 0 {
			last = o.h.routed[len(o.h.routed)-1].opener.ID
		}
		return exitcode.ActionRequiredError("item %s has a finished assignment %s; pass --reopen to start a new one", o.Item, last)
	}
	if o.card != nil {
		if !o.Reopen && o.card.Status == "in_progress" && o.card.Assignee != "" && o.card.Assignee != o.To {
			return exitcode.ActionRequiredError("card %s is assigned to %s outside this queue; move it from there or pass --reopen", o.Item, o.card.Assignee)
		}
		if o.Body == "" {
			o.Body = o.card.Description
		}
		if o.Subject == "" {
			o.Subject = o.card.Title
		}
	}
	return o.todo("")
}

func (o *operation) move() error {
	if o.currentRouted() != nil {
		return exitcode.UsageError("move is not supported for a remote host assignment; finish or withdraw the remote assignment before assigning locally")
	}
	for _, candidate := range o.h.routed {
		if !candidate.closed {
			return exitcode.ActionRequiredError("multiple open assignments; inspect %s", o.Result.Thread)
		}
	}
	requests := o.h.requests
	if len(requests) == 0 {
		return exitcode.UsageError("move requires an existing assignment to a different seat")
	}
	old := requests[len(requests)-1]
	var next *thread.Obligation
	if old.Owner.Handle == o.To {
		if len(requests) < 2 {
			return exitcode.UsageError("move requires an existing assignment to a different seat")
		}
		next, old = old, requests[len(requests)-2]
		if old.Owner.Handle == o.To || !moveSuccessor(old, next) {
			return exitcode.ActionRequiredError("destination request does not follow the original")
		}
		if id, _ := thread.ReplacementID(next.Opener, next.ClosedBy); id != "" {
			return exitcode.ActionRequiredError("destination assignment was replaced by %s", id)
		}
	}
	if o.Expect != "" && o.Expect != old.Opener.ID {
		return o.staleAssignment()
	}
	if o.Actor != thread.HumanHandle && (old.Requester.Handle != o.Actor || (next != nil && next.Requester.Handle != o.Actor)) {
		return exitcode.UsageError("only the original requester %s or %s may move this item", old.Requester.Handle, thread.HumanHandle)
	}
	for _, ob := range requests {
		if ob != old && ob != next && ob.Open() {
			return exitcode.ActionRequiredError("multiple open assignments; inspect %s", o.Result.Thread)
		}
	}
	if o.card != nil && next == nil && o.card.Assignee != "" && o.card.Assignee != o.To && o.card.Assignee != old.Owner.Handle {
		return exitcode.ActionRequiredError("card %s is held by %s, neither predecessor %s nor target %s; leave its assignment unchanged", o.Item, o.card.Assignee, old.Owner.Handle, o.To)
	}
	if next == nil && !old.Open() {
		return exitcode.UsageError("move requires an existing assignment to a different seat")
	}
	if next != nil {
		o.Result.Opener, o.Result.BusCommitted = next.Opener.ID, true
		if reason, ok := next.Opener.Context[boardcontract.DispatchMoveReason].(string); ok && reason != "" {
			o.Reason = reason
		}
		if old.Closed {
			o.Result.Settlement = old.ClosedBy.ID
			if _, reason := thread.ReplacementID(old.Opener, old.ClosedBy); reason != "" {
				o.Reason = reason
			}
			o.completedMoveReplay = next.Closed
		}
	}
	recipients := []string{old.Owner.Handle}
	if next == nil {
		recipients = append(recipients, o.To)
	}
	if o.Preflight != nil {
		if err := o.Preflight(recipients...); err != nil {
			return err
		}
	}
	if next == nil {
		if o.Body == "" {
			var err error
			o.Body, err = originalBody(old.Opener)
			if err != nil {
				return err
			}
		}
		o.Subject = old.Opener.Subject
		if !time.Now().After(old.Opener.RawTime) {
			return exitcode.ActionRequiredError("original request is ahead of the local clock")
		}
		if err := o.todo(old.Opener.ID); err != nil {
			return err
		}
	}
	o.moveFrom = old.Owner.Handle
	o.Result.Assignee = o.To
	ctx := map[string]any{thread.SupersededBy: o.Result.Opener, "settlement_reason": o.Reason}
	if o.Actor != old.Requester.Handle {
		ctx[thread.SettledForContextKey] = old.Requester.Handle
	}
	m := Message{
		To: old.Owner.Handle, Ref: old.Opener.ID, Kind: format.KindDecision,
		Label: thread.SettledThrough, Notify: format.NotifyPassive, Subject: "Reassigned to " + o.To, Body: o.Reason,
		Context: ctx,
	}
	if o.Result.Settlement == "" {
		if err := o.send("settle", m, &o.Result.Settlement); err != nil {
			return err
		}
	}
	o.Result.Notice = o.h.notice(m.Ref, o.Actor, m.To, "moved", "")
	if o.Result.Notice != "" {
		return nil
	}
	return o.send("stop_notice", Message{
		To: m.To, Ref: m.Ref, Kind: format.KindStatus, Label: "moved", Notify: format.NotifyWake,
		Subject: m.Subject, Body: "Stop work on this assignment. " + o.Reason,
	}, &o.Result.Notice)
}

func (o *operation) finishAssignment() (*thread.Obligation, error) {
	if len(o.h.requests) == 0 {
		return nil, exitcode.UsageError("no retained assignment for %s", o.Item)
	}
	current := o.h.requests[len(o.h.requests)-1]
	if successor, _ := thread.ReplacementID(current.Opener, current.ClosedBy); successor != "" {
		return nil, exitcode.ActionRequiredError("latest assignment was replaced by %s; inspect %s", successor, o.Result.Thread)
	}
	for _, ob := range o.h.requests[:len(o.h.requests)-1] {
		if ob.Open() {
			return nil, exitcode.ActionRequiredError("an earlier assignment is still open; complete dispatch move first")
		}
	}
	for _, candidate := range o.h.routed {
		if !candidate.closed {
			return nil, exitcode.ActionRequiredError("multiple open assignments; inspect %s", o.Result.Thread)
		}
	}
	seat := current.Owner.Handle
	if o.Actor == seat {
		return nil, exitcode.UsageError("assignees cannot finish their own item")
	}
	return current, nil
}

// Resolve the PR and establish the actor's authority before a merge or completion.
func (o *operation) assignmentPR(requester string) (DispatchPR, error) {
	external := ""
	if o.card != nil {
		external = o.card.ExternalRef
	}
	pr, err := o.PullRequest(o.Item, external, o.PR)
	if err == nil && pr.Number != 0 && !pr.Linked && o.Actor != requester && o.Actor != thread.HumanHandle {
		return pr, exitcode.ActionRequiredError("PR #%d has no link to %s; link it on the card, add a Bead: %s trailer, or ask the requester to finish", pr.Number, o.Item, o.Item)
	}
	return pr, err
}

func (o *operation) preflightFinish(current *thread.Obligation) error {
	if o.Preflight == nil {
		return nil
	}
	seat, requester := current.Owner.Handle, current.Requester.Handle
	finishRequester := thread.DispatchFinishRequester(o.h.requests, current).Handle
	inherited := o.Actor == finishRequester && o.Actor != requester
	authorized := inherited || o.Actor == requester || o.Actor == thread.HumanHandle
	recipients := []string{requester}
	if authorized {
		recipients = []string{seat}
		if inherited {
			recipients = append(recipients, thread.HumanHandle)
		}
	}
	return o.Preflight(recipients...)
}

func (o *operation) currentRouted() *routedAssignment {
	if len(o.h.routed) == 0 {
		return nil
	}
	current := o.h.routed[len(o.h.routed)-1]
	if len(o.h.requests) == 0 {
		return current
	}
	local := o.h.requests[len(o.h.requests)-1].Opener
	if local.RawTime.After(current.opener.RawTime) || (local.RawTime.Equal(current.opener.RawTime) && local.ID > current.opener.ID) {
		return nil
	}
	return current
}

func (o *operation) finish(landed *DispatchPR) error {
	if current := o.currentRouted(); current != nil {
		for _, ob := range o.h.requests {
			if ob.Open() {
				return exitcode.ActionRequiredError("multiple open assignments; inspect %s", o.Result.Thread)
			}
		}
		for _, candidate := range o.h.routed {
			if candidate != current && !candidate.closed {
				return exitcode.ActionRequiredError("multiple open assignments; inspect %s", o.Result.Thread)
			}
		}
		return o.finishRouted(current, landed)
	}
	current, err := o.finishAssignment()
	if err != nil {
		return err
	}
	seat, requester := current.Owner.Handle, current.Requester.Handle
	finishRequester := thread.DispatchFinishRequester(o.h.requests, current).Handle
	inherited := o.Actor == finishRequester && o.Actor != requester
	authorized := inherited || o.Actor == requester || o.Actor == thread.HumanHandle
	if err := o.preflightFinish(current); err != nil {
		return err
	}
	if o.Disposition != "" && !authorized {
		return exitcode.UsageError("a disposition requires the original requester or user")
	}
	var pr DispatchPR
	if o.Disposition == "" || o.PR != 0 {
		pr, err = o.assignmentPR(finishRequester)
		if err != nil {
			return err
		}
	}
	if o.Disposition == "" {
		if landed != nil && (!sameLandingPR(*landed, pr) || pr.State != "MERGED" || pr.Commit != landed.Commit) {
			return fmt.Errorf("PR changed before finish")
		}
		if pr.Number == 0 || pr.State != "MERGED" || !format.IsValidCommitOID(pr.Commit) || pr.MergedAt.IsZero() {
			return fmt.Errorf("finish requires a verified merged PR and merge commit")
		}
		if current.Opener.RawTime.IsZero() {
			return exitcode.ActionRequiredError("current assignment has no valid opener time")
		}
		if pr.MergedAt.Before(current.Opener.RawTime.Truncate(time.Second)) {
			return exitcode.ActionRequiredError("PR #%d merged before the current assignment opened; new work is required", pr.Number)
		}
		o.Reason = fmt.Sprintf("Merged %s#%d at %s", pr.Repo, pr.Number, pr.Commit)
	} else if o.PR != 0 && (pr.Number != o.PR || pr.Repo == "") {
		return fmt.Errorf("withdrawn PR identity is incomplete")
	} else if o.PR != 0 && pr.State == "MERGED" {
		return fmt.Errorf("cannot withdraw merged PR #%d", pr.Number)
	}
	o.Result.Opener = current.Opener.ID
	o.Result.Assignee = seat
	o.Result.BusClosed = current.Closed
	if !current.Closed && !current.Open() {
		return exitcode.ActionRequiredError("assignment state is unresolved")
	}
	outcome := o.Disposition
	if outcome == "" {
		outcome = fmt.Sprintf("gh-%d", pr.Number)
	}
	recordEvents := func() {
		if landed == nil && o.Disposition == "" {
			o.emitFinishEvents(current, pr)
		}
	}
	if current.Closed {
		// Replay also backfills missing delivery evidence. It does not settle
		// or change the tracker again.
		o.Result.BusCommitted = true
		recordEvents()
		if inherited && (o.recordedFinish(current) || (current.ClosedBy != nil && current.ClosedBy.From == seat)) {
			return o.notifyOwnerOfFinish(current, outcome)
		}
		return nil
	}
	m := Message{To: seat, Kind: format.KindDecision, Subject: o.Reason, Body: o.Reason, Ref: current.Opener.ID, Label: "done", Notify: format.NotifyPassive,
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
			recordEvents()
			return nil
		}
		if err := o.send("completion_notice", m, &o.Result.Notice); err != nil {
			return err
		}
		recordEvents()
		return nil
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
	if err == nil {
		recordEvents()
	}
	if err == nil && inherited {
		return o.notifyOwnerOfFinish(current, outcome)
	}
	return err
}

// Deliver the owner notice separately so a retry can finish that leg after
// settlement, without publishing a second decision or closing a newer item.
func (o *operation) notifyOwnerOfFinish(current *thread.Obligation, outcome string) error {
	o.Result.Notice = o.h.notice(current.Opener.ID, o.Actor, thread.HumanHandle, "done", o.Reason)
	if o.Result.Notice != "" {
		return nil
	}
	return o.send("completion_notice", Message{
		To: thread.HumanHandle, Ref: current.Opener.ID, Kind: format.KindStatus, Label: "done",
		Notify: format.NotifyWake, Subject: o.Reason, Body: "Finished " + o.Item + ". " + o.Reason,
		Context: map[string]any{format.DispatchFinish: outcome},
	}, &o.Result.Notice)
}
