package dispatch

import (
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// WIP is the profile that the project chose and fresh facts from its board.
type WIP struct {
	Profile boardcontract.WIPProfile
	Facts   boardcontract.WIPFacts
}

func (w *WIP) knows(session, handle string) bool {
	return slices.Contains(w.Facts.Seats, boardcontract.WIPSeat{Session: session, Handle: handle})
}

// hold explains each limit that stops handle from starting one more task. It
// is empty when both admit the task. Beads is newer than the board facts, so
// active, the seat's local tasks, decides what the seat holds: a task closed
// since the last sync is gone, and one claimed since then counts.
func (w *WIP) hold(root thread.ScanRoot, handle string, active []Card, tracker Tracker) (string, error) {
	var holds []string
	if w.knows(root.Session, handle) {
		held, err := w.held(root, handle, active)
		if err != nil {
			return "", err
		}
		if text := w.Profile.SeatHold(handle, held, w.Facts.Stale); text != "" {
			holds = append(holds, text)
		}
	}
	text, err := w.reviewHold(tracker)
	if err != nil {
		return "", err
	}
	if text != "" {
		holds = append(holds, text)
	}
	return strings.Join(holds, "\n"), nil
}

// held lists the tasks that use an execution slot of the seat. A task in
// review uses board capacity instead.
func (w *WIP) held(root thread.ScanRoot, handle string, active []Card) ([]string, error) {
	var held []string
	for _, card := range active {
		if card.excludedReason == "" && !w.Facts.InReview(card.ID) {
			held = append(held, card.ID)
		}
	}
	sessions := 0
	for _, seat := range w.Facts.Seats {
		if seat.Handle == handle {
			sessions++
		}
	}
	if sessions < 2 || len(held) == 0 {
		return held, nil
	}
	// Beads names only the handle. The open request in this session's queue
	// proves which of the tasks belong to this seat.
	_, red, err := thread.ScanObligations([]thread.ScanRoot{root}, time.Time{}, nil)
	if err != nil {
		return nil, err
	}
	own := map[string]bool{}
	for _, ob := range red.Obligations {
		if ob.Open() && ob.Opener.Kind == format.KindTodo && ob.Owner == (thread.Participant{Handle: handle, Session: root.Session}) {
			if item, ok, err := format.ParseTaskRef(ob.Opener.Context); err == nil && ok {
				own[item] = true
			}
		}
	}
	return slices.DeleteFunc(held, func(id string) bool { return !own[id] }), nil
}

// reviewHold drops tasks closed since the last sync before it holds work.
func (w *WIP) reviewHold(tracker Tracker) (string, error) {
	f := w.Facts
	text := w.Profile.ReviewHold(f.LiveBuilders, f.Merged, f.Reviews)
	if text == "" || tracker == nil {
		return text, nil
	}
	var tasks []string
	for _, r := range f.Reviews {
		if r.Task != "" {
			tasks = append(tasks, r.Task)
		}
	}
	if len(tasks) == 0 {
		return text, nil
	}
	closed, err := tracker.Closed(tasks)
	if err != nil {
		return "", err
	}
	open := slices.DeleteFunc(slices.Clone(f.Reviews), func(r boardcontract.WIPReview) bool { return closed[r.Task] })
	return w.Profile.ReviewHold(f.LiveBuilders, f.Merged, open), nil
}

// checkWIP holds an assignment that starts new work over a limit. Work that
// the seat already holds, or that waits in review, is not a new start.
func (o *operation) checkWIP() error {
	if o.WIP == nil || o.ForceWIP != "" || o.WIP.Facts.InReview(o.Item) {
		return nil
	}
	var active []Card
	if o.card != nil {
		if o.card.IssueType == "epic" || o.card.Status == "in_progress" && o.card.Assignee == o.To {
			return nil
		}
		var err error
		if active, err = o.Tracker.ActiveFor(o.To); err != nil {
			return err
		}
	}
	hold, err := o.WIP.hold(o.Root, o.To, active, o.Tracker)
	if err != nil {
		return err
	}
	if hold != "" {
		return exitcode.ActionRequiredError("%s\nadd --force-wip '<reason>' to assign %s anyway", hold, o.Item)
	}
	return nil
}
