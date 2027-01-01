package plan

import (
	"slices"
	"strings"
)

// Explain says who takes item id and why, and for each other live seat of this
// host why not, at the moment when Compute places the item. A waiting seat has
// the verb Wait. An item that no seat can take in its stage gives one Wait
// without a seat. The result is empty when world has no such item.
func Explain(world World, id string) []Move {
	c := newComputer(world)
	var out []Move
	for _, notice := range c.notices {
		if notice.Item == id {
			out = append(out, notice)
		}
	}
	at := slices.IndexFunc(c.items, func(i Item) bool { return i.ID == id })
	last := -1
	for i, s := range c.slots {
		if s.item == at {
			last = i
		}
	}
	if last < 0 {
		for _, move := range c.duties {
			if move.Item == id {
				out = append(out, move)
			}
		}
		if at < 0 || len(out) > 0 {
			return out
		}
		return []Move{{Verb: Wait, Item: id, Because: c.stageReason(c.items[at])}}
	}
	for i := range last {
		c.place(i)
	}
	others := map[int]Reason{}
	for seat := range c.seats {
		if !c.localLive(seat) {
			continue
		}
		if reason, blocked := c.refusal(last, seat); blocked {
			others[seat] = reason
		} else if c.free(seat) == 0 {
			others[seat] = because(ReasonNoFreeWorker, nil)
		} else {
			numbers := map[string]float64{"open_builds": float64(c.open[seat])}
			if c.slots[last].verb == Inspect {
				if rate := c.estimates.rejection(c.seats[seat].id()); rate >= 0 {
					numbers["reviewer_rejection_rate"] = rate
				}
			}
			others[seat] = because(ReasonOtherSeatFirst, numbers)
		}
	}
	c.place(last)
	for _, move := range c.moves() {
		if move.Item == id {
			out = append(out, move)
			delete(others, c.seatIndex(move.Seat))
		}
	}
	for seat := range c.seats {
		if reason, ok := others[seat]; ok {
			out = append(out, Move{Seat: c.seats[seat].id(), Verb: Wait, Item: id, Because: reason})
		}
	}
	if len(out) == 0 {
		r := c.stageReason(c.items[at])
		if c.items[at].Stage != Ready || c.items[at].AssigneeName == "" {
			r = because(ReasonNoFreeWorker, nil)
			r.Text, r.WaitFor = "no seat runs on this host now", "a seat to start"
		}
		out = append(out, Move{Verb: Wait, Item: id, Because: r})
	}
	return out
}

func (c *computer) stageReason(item Item) Reason {
	names := func(ids ...string) string {
		var out []string
		for _, id := range ids {
			if seat := c.seatIndex(id); seat >= 0 {
				id = c.seats[seat].Handle
			}
			out = append(out, id)
		}
		return strings.Join(out, ", ")
	}
	r := because(ReasonStage, nil)
	switch {
	case item.Parked || item.Stage == Parked:
		r.WaitFor = "the event it is parked for"
	case item.Stage == Ready && len(item.Blockers) > 0:
		r.WaitFor = strings.Join(item.Blockers, ", ")
	case item.Stage == Ready && item.AssigneeName != "":
		r.Text = "assigned to " + item.AssigneeName + ", who is not running"
	case item.Stage == Building && item.Holder == "":
		r.Text = "its builder is not known"
	case item.Stage == Building:
		r.WaitFor = names(item.Holder) + ", who builds it"
	case item.Stage == Rework && item.ExternalAuthor != "":
		r.Text = "reviewer asks " + item.ExternalAuthor + " to repair it"
	case item.Stage == Rework && len(item.Working) == 0:
		r.Text = "its repairer is not known"
	case item.Stage == Rework:
		r.WaitFor = names(item.Working...) + ", who repairs it"
	case item.Stage == Merge || item.Stage == Review && item.readersNeeded() == 0:
		r.WaitFor = "its merge"
	case item.Stage == Review:
		r.WaitFor = "the result of its review"
	case item.Stage == Owner:
		r.WaitFor = "the owner"
	case item.Stage == Merged:
		r.WaitFor = "a release"
	case item.Stage == Released:
		r.Text = "it is released"
	}
	return r
}
