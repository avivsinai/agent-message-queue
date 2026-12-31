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
	at := slices.IndexFunc(c.items, func(i Item) bool { return i.ID == id })
	if at < 0 {
		return nil
	}
	last := -1
	for i, s := range c.slots {
		if s.item == at {
			last = i
		}
	}
	if last < 0 {
		return []Move{{Verb: Wait, Item: id, Because: stageReason(c.items[at])}}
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
	var out []Move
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
		r := because(ReasonNoFreeWorker, nil)
		r.WaitFor = "a live seat on this host"
		out = append(out, Move{Verb: Wait, Item: id, Because: r})
	}
	return out
}

func stageReason(item Item) Reason {
	r := because(ReasonStage, nil)
	switch {
	case item.Parked || item.Stage == Parked:
		r.WaitFor = "the event that ends its parking"
	case item.Stage == Ready:
		r.WaitFor = strings.Join(item.Blockers, ", ")
	case item.Stage == Building:
		r.WaitFor = item.Holder + ", who builds it"
	case item.Stage == Rework:
		r.WaitFor = strings.Join(item.Working, ", ") + ", who repairs it"
	case item.Stage == Review:
		r.WaitFor = "the verdict of its reviewers"
	case item.Stage == Owner:
		r.WaitFor = "the owner"
	case item.Stage == Merged:
		r.WaitFor = "a release"
	case item.Stage == Released:
		r.Text = "it is released"
	}
	return r
}
