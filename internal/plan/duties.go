package plan

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// ProjectLines are reminders for a person. They are never claims for a seat.
func (p Plan) ProjectLines() []string {
	lines := slices.Clone(p.Notices)
	if len(p.OldReady) != 0 {
		aged := make([]string, 0, len(p.OldReady))
		for _, item := range p.OldReady {
			aged = append(aged, fmt.Sprintf("%s (%s)", item.Item, Span(item.Hours)))
		}
		lines = append(lines, "Ready for over 72 hours without a start: "+strings.Join(aged, ", ")+". Raise the priority, split the work or close it.")
	}
	return lines
}

// A role identifies a single declared seat. A duplicate declaration does
// not give one of the seats authority when the other goes offline.
func (c *computer) roleSeat(role string) int {
	found := -1
	for i, seat := range c.seats {
		if seat.Host != c.world.Host || seat.External || seat.Role != role {
			continue
		}
		if found >= 0 {
			return -1
		}
		found = i
	}
	return found
}

func (c *computer) duty(seat int, move Move, notice, missing string) {
	if seat >= 0 && c.free(seat) > 0 {
		move.Seat = c.seats[seat].id()
		c.duties = append(c.duties, move)
		c.assigned[seat]++
		return
	}
	if seat >= 0 {
		missing = c.seats[seat].Handle + " has no free worker."
	}
	c.notices = append(c.notices, Move{Item: move.Item, Verb: Wait, Because: Reason{Code: move.Because.Code, Text: notice + ". " + missing}})
}

func (c *computer) planDuties() {
	releaser := c.roleSeat("release")
	releases := slices.Clone(c.world.Releases)
	slices.SortFunc(releases, func(a, b ReleaseState) int {
		if order := a.Oldest.Compare(b.Oldest); order != 0 {
			return order
		}
		return cmp.Compare(a.Repo, b.Repo)
	})
	for _, r := range releases {
		if r.Running == nil || r.Count > 0 && (r.Oldest.IsZero() || r.Oldest.After(c.world.Now)) {
			c.unknown("release", r.Repo, "", "not known if a release is due")
			continue
		}
		if *r.Running || r.Count <= 0 {
			continue
		}
		c.pending += r.Count
		age := c.world.Now.Sub(r.Oldest).Hours()
		changes := fmt.Sprintf("%d merged changes", r.Count)
		if r.Count == 1 {
			changes = "1 merged change"
		}
		reason := Reason{Code: ReasonReleaseDue, Text: changes, Numbers: map[string]float64{
			"changes": float64(r.Count), "oldest_hours": age,
		}}
		c.duty(releaser, Move{Verb: Release, Item: r.Repo, Because: reason},
			"Release due for "+r.Repo+": "+changes+", oldest waits "+Span(age), "No single seat is named for releases.")
	}

	lead := c.roleSeat("lead")
	for _, item := range c.items {
		if item.Parked || item.OwnerGate && !item.OwnerApproved {
			continue
		}
		if item.Stage == Ready && len(item.Blockers) == 0 && !item.ReadySince.IsZero() {
			if age := c.world.Now.Sub(item.ReadySince); age > 72*time.Hour {
				c.oldReady = append(c.oldReady, ReadyAge{Item: item.ID, Hours: age.Hours()})
			}
		}
		if reason, ok := c.stalled(item); ok {
			c.duty(lead, Move{Verb: Unstick, Item: item.ID, Because: reason},
				"Check "+item.ID+": "+reason.String(), "No single lead is named.")
		}
	}
}

func (c *computer) stalled(item Item) (Reason, bool) {
	if item.Since.IsZero() || item.Holder == "" || item.HolderUnknown {
		return Reason{}, false
	}
	z := sizeOf(item.Class)
	var times stageTimes
	switch item.Stage {
	case Building:
		times = c.estimates.build[z]
	case Review:
		times = c.estimates.review[z]
	case Rework:
		times = c.estimates.repair[z]
	default:
		return Reason{}, false
	}
	threshold, known := times.slowAfter()
	age := c.world.Now.Sub(item.Since)
	if !known || age <= threshold {
		return Reason{}, false
	}
	event, at := item.LastEvent, item.LastEventAt
	if event == "" || at.Before(item.Since) || at.After(c.world.Now) {
		event, at = "entered "+item.Stage.Word(), item.Since
	}
	holder := item.Holder
	if i := c.seatIndex(holder); i >= 0 {
		holder = c.seats[i].Handle
	}
	text := fmt.Sprintf("held by %s, last event %s at %s", holder, event, at.UTC().Format(time.RFC3339))
	return Reason{Code: ReasonStalled, Text: text, Numbers: map[string]float64{
		"stage_hours": age.Hours(), "threshold_hours": threshold.Hours(), "samples": float64(times.n),
	}}, true
}
