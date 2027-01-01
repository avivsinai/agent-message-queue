package plan

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

type slot struct {
	item      int
	verb      Verb
	seat      int
	remaining float64
	index     float64
	priority  int
}

type budget struct {
	name  string
	left  float64
	use   float64
	reset time.Time
}

type computer struct {
	world     World
	items     []Item
	seats     []Seat
	seatByID  map[string]int
	open      []int // admission holds, including review when a reviewer exists
	spend     []int // active build/rework tasks that use account budget
	busy      []int
	assigned  []int
	duties    []Move
	notices   []Move
	oldReady  []ReadyAge
	pending   int
	slots     []slot
	estimates estimates
	budgets   map[string][]budget
	unknowns  map[string]Unknown
	starting  map[string]map[Size]int
}

// Compute derives a plan only from world. It neither mutates world nor reads
// any state outside it.
func Compute(world World) Plan {
	c := newComputer(world)
	available := c.available()
	for i := range c.slots {
		c.place(i)
	}
	p := Plan{
		Project: world.Project, Generation: world.Generation, ComputedAt: world.Now,
		Moves: c.moves(), Stages: c.stages(available), Estimates: c.estimates.report(),
		OldReady: c.oldReady,
	}
	for _, notice := range c.notices {
		p.Notices = append(p.Notices, notice.Because.String())
	}
	p.Constraint = c.constraint(available)
	c.discloseStartingValues()
	for _, u := range c.unknowns {
		p.Unknown = append(p.Unknown, u)
	}
	sort.Slice(p.Unknown, func(i, j int) bool {
		a, b := p.Unknown[i], p.Unknown[j]
		return strings.Join([]string{a.Field, a.Item, a.Seat, a.Effect}, "\x00") < strings.Join([]string{b.Field, b.Item, b.Seat, b.Effect}, "\x00")
	})
	return p
}

// newComputer reserves free workers for declared duties, then ranks the rest.
func newComputer(world World) *computer {
	c := &computer{
		world: world, items: slices.Clone(world.Items), seats: slices.Clone(world.Seats),
		seatByID: map[string]int{}, budgets: map[string][]budget{}, unknowns: map[string]Unknown{},
	}
	sort.Slice(c.items, func(i, j int) bool { return c.items[i].ID < c.items[j].ID })
	sort.Slice(c.seats, func(i, j int) bool { return c.seats[i].id() < c.seats[j].id() })
	c.open, c.spend, c.busy, c.assigned = make([]int, len(c.seats)), make([]int, len(c.seats)), make([]int, len(c.seats)), make([]int, len(c.seats))
	c.estimates = readEstimates(world.History)
	for i, seat := range c.seats {
		c.seatByID[seat.id()] = i
		if seat.live() && c.estimates.reject[seat.id()].n == 0 {
			effect := "the average of the project was used"
			if c.estimates.projectReject.n == 0 {
				effect = "no past reviews; the seat with fewer open builds reviews first"
			}
			c.unknown("reviewer_rejection", "", seat.id(), effect)
		}
	}
	c.readAccounts()
	c.readMachines()
	c.deriveHolds()
	c.planDuties()
	c.makeSlots()
	return c
}

// place gives slot i to the first free seat that is allowed.
func (c *computer) place(i int) {
	if free := c.freeSeats(i); len(free) > 0 {
		c.assign(i, free[0])
	}
}

func (c *computer) readAccounts() {
	for _, account := range c.world.Accounts {
		for _, window := range account.Windows {
			field := "account." + account.ID + "." + window.Name
			fresh := window.Used != nil && *window.Used >= 0 && *window.Used <= 1 && !window.ReadAt.IsZero() &&
				!window.ReadAt.Before(c.world.Now.Add(-5*time.Minute)) && window.Reset.After(c.world.Now)
			if !fresh {
				c.unknown(field, "", "", "this usage limit was not counted")
				continue
			}
			starts := 0
			begin := window.Reset.Add(-window.Period)
			for _, row := range c.world.History {
				if row.Kind == Build && row.Account == account.ID && !row.StartedAt.Before(begin) && !row.StartedAt.After(c.world.Now) {
					starts++
				}
			}
			if starts < 5 {
				c.unknown(field, "", "", "fewer than five builds in it; this usage limit was not counted")
				continue
			}
			c.budgets[account.ID] = append(c.budgets[account.ID], budget{
				name: window.Name, left: 1 - *window.Used, use: *window.Used / float64(starts), reset: window.Reset,
			})
		}
	}
	for id := range c.budgets {
		sort.Slice(c.budgets[id], func(i, j int) bool {
			a, b := c.budgets[id][i], c.budgets[id][j]
			if a.name != b.name {
				return a.name < b.name
			}
			return a.reset.Before(b.reset)
		})
	}
	for _, seat := range c.seats {
		if !seat.live() {
			continue
		}
		if seat.Account == "" {
			c.unknown("usage", "", seat.id(), "this seat has no account; no usage limit was counted")
		} else if len(c.budgets[seat.Account]) == 0 {
			c.unknown("account."+seat.Account, "", seat.id(), "this account has no usable usage window; no usage limit was counted")
		}
	}
}

func (c *computer) readMachines() {
	if len(c.world.Machines) == 0 {
		c.unknown("machine."+c.world.Host, "", "", "machine load was not read; load is informational and does not stop work")
		return
	}
	known := map[string]bool{}
	for _, m := range c.world.Machines {
		if m.Load != nil && m.Cores != nil && !m.ReadAt.IsZero() && !m.ReadAt.Before(c.world.Now.Add(-5*time.Minute)) {
			known[m.Host] = true
		}
	}
	for _, seat := range c.seats {
		if seat.live() && !known[seat.Host] {
			c.unknown("machine."+seat.Host, "", seat.id(), "the load of this machine was not counted")
		}
	}
}

func (c *computer) deriveHolds() {
	for _, item := range c.items {
		if item.Parked {
			continue
		}
		for _, id := range item.Working {
			if seat := c.seatIndex(id); seat >= 0 {
				c.busy[seat]++
			}
		}
		holder := c.seatIndex(item.Holder)
		if holder < 0 {
			continue
		}
		switch item.Stage {
		case Building, Rework:
			c.open[holder]++
			c.spend[holder]++
		case Review:
			if c.hasReviewer(item) {
				c.open[holder]++
			}
		case Owner:
			c.open[holder]++
		}
	}
}

func (c *computer) hasReviewer(item Item) bool {
	for _, seat := range c.seats {
		if seat.live() && !slices.Contains(item.Authors, seat.id()) {
			return true
		}
	}
	return false
}

func (c *computer) remaining(item Item) float64 {
	ownerWait := 0.0
	if item.NeedsOwner || item.Stage == Owner {
		if c.world.Owner.AnswersPerDay == nil || *c.world.Owner.AnswersPerDay <= 0 {
			c.unknown("owner_answers", item.ID, "", "no time was added for the owner's answer")
		} else if !c.world.Owner.OpenQuestionsKnown {
			c.unknown("owner_questions", "", "", "no time was added for the owner queue")
		} else {
			ownerWait = 24 * float64(c.world.Owner.OpenQuestions) / *c.world.Owner.AnswersPerDay
		}
	}
	if item.Stage == Owner {
		return ownerWait
	}
	age := 0.0
	if !item.Since.IsZero() {
		age = c.world.Now.Sub(item.Since).Hours()
	}
	c.noteEstimateTimes(item)
	return c.estimates.remaining(item, age, ownerWait)
}

func (c *computer) makeSlots() {
	for i, item := range c.items {
		if item.HolderUnknown {
			c.unknown("holder", item.ID, "", "the seat is not counted as busy")
		}
		if item.Stage == Review && item.AuthorUnknown && strings.HasPrefix(item.ID, "#") {
			c.unknown("author", item.ID, "", "check that the reviewer did not build it")
		}
		if item.Class == SizeUnknown {
			c.unknown("class", item.ID, "", "counted as medium size")
		}
		if item.Priority == PriorityUnknown {
			c.unknown("priority", item.ID, "", "counted as priority 2")
		}
		if item.Parked {
			continue
		}
		verb := Build
		switch {
		case item.Stage == Review && item.readersNeeded() > 0:
			verb = Inspect
		case item.Stage == Rework && item.ExternalAuthor != "":
			continue
		case item.Stage == Rework && len(item.Working) == 0:
			verb = Repair
		case item.Stage != Ready || len(item.Blockers) > 0:
			continue
		}
		remaining := c.remaining(item)
		priority := int(item.Priority)
		if priority < 0 || priority > 4 {
			priority = 2
		}
		weight := [...]float64{8, 4, 2, 1, .5}[priority]
		count := 1
		if verb == Inspect {
			count = item.readersNeeded()
		}
		for range count {
			c.slots = append(c.slots, slot{item: i, verb: verb, seat: -1, remaining: remaining, index: weight / max(remaining, .000001), priority: priority})
		}
	}
	sort.Slice(c.slots, func(i, j int) bool {
		a, b := c.slots[i], c.slots[j]
		if a.index != b.index {
			return a.index > b.index
		}
		ia, ib := c.items[a.item], c.items[b.item]
		if a.priority != b.priority {
			return a.priority < b.priority
		}
		if ia.Since.IsZero() != ib.Since.IsZero() {
			return !ia.Since.IsZero()
		}
		if !ia.Since.Equal(ib.Since) {
			return ia.Since.Before(ib.Since)
		}
		return ia.ID < ib.ID
	})
}

func (c *computer) free(seat int) int {
	return max(0, c.seats[seat].workers()-c.busy[seat]-c.assigned[seat])
}

func (c *computer) localLive(seat int) bool {
	return c.seats[seat].live() && c.seats[seat].Host == c.world.Host
}

// refusal is the only admission, budget, and hard-rule decision. Assignment,
// stage availability, and wait explanations all use this same answer.
func (c *computer) refusal(si, seat int) (Reason, bool) {
	s, item := c.slots[si], c.items[c.slots[si].item]
	if item.OwnerGate && !item.OwnerApproved {
		numbers := map[string]float64{}
		if c.world.Owner.OpenQuestionsKnown {
			numbers["open_questions"] = float64(c.world.Owner.OpenQuestions)
		}
		r := because(ReasonOwnerGate, numbers)
		r.WaitFor = "the owner's answer"
		return r, true
	}
	if s.verb == Build && item.AssigneeName != "" && item.Assignee != c.seats[seat].id() {
		return Reason{Code: ReasonHardRule, Text: "only " + item.AssigneeName + " may build this assigned item"}, true
	}
	if s.verb == Inspect {
		id := c.seats[seat].id()
		if len(item.Asked) > 0 && !slices.Contains(item.Asked, id) {
			askedLive := false
			for _, asked := range item.Asked {
				if at := c.seatIndex(asked); at >= 0 && c.seats[at].live() &&
					!slices.Contains(item.Read, asked) && !slices.Contains(item.Working, asked) && !slices.Contains(item.Authors, asked) {
					askedLive = true
					break
				}
			}
			if askedLive {
				return Reason{Code: ReasonHardRule, Text: "a requested reviewer has not reviewed and is running"}, true
			}
		}
		duplicate := slices.Contains(item.Authors, id) || slices.Contains(item.Read, id) || slices.Contains(item.Working, id)
		for _, other := range c.slots {
			duplicate = duplicate || other.item == s.item && other.verb == Inspect && other.seat == seat
		}
		if duplicate {
			return hardRule("nobody reviews their own change, or one change twice", "a review by another seat", map[string]float64{"required_reviews": float64(item.reviews())})
		}
		return Reason{}, false
	}
	id := c.seats[seat].id()
	if !slices.Contains(item.Authors, id) {
		builder := -1
		if len(item.Authors) > 0 {
			builder = c.seatIndex(item.Authors[0])
		}
		builderLive := builder >= 0 && c.seats[builder].live()
		if len(item.Authors) >= 2 && builderLive {
			return hardRule("two seats already wrote this change", "the seat that built it", map[string]float64{"authors": 2})
		}
		now, after, others := 0, 0, 0
		for _, other := range c.seats {
			if other.live() && other.id() != id {
				others++
			}
			if !other.live() || slices.Contains(item.Authors, other.id()) {
				continue
			}
			now++
			if other.id() != id {
				after++
			}
		}
		if after < min(item.reviews(), others) {
			return hardRule("if this seat writes it, too few seats are left to review it", "another seat that can review it", map[string]float64{"reviewers_before": float64(now), "reviewers_after": float64(after)})
		}
	}
	if s.verb == Build && c.open[seat] >= OpenBuildsPerWorker*c.seats[seat].workers() {
		r := because(ReasonBuildAdmission, map[string]float64{"open_builds": float64(c.open[seat]), "admission": float64(OpenBuildsPerWorker * c.seats[seat].workers())})
		r.WaitFor = "one of them to merge"
		return r, true
	}
	account := c.seats[seat].Account
	holder := c.seatIndex(item.Holder)
	extra := 0
	if s.verb == Build || s.verb == Repair && (holder < 0 || c.seats[holder].Account != account) {
		extra = 1
	}
	return c.accountBudgetRefusal(seat, extra, nil)
}

// HasKnownAccountBudget reports whether the seat's login has at least one
// usable usage window. An unknown budget never becomes a zero limit.
func HasKnownAccountBudget(world World, seatID string) bool {
	c := newComputer(world)
	seat := c.seatIndex(seatID)
	return seat >= 0 && len(c.budgets[c.seats[seat].Account]) > 0
}

// AccountBudgetRefusal applies the planner's login-budget rule to one extra
// build. fresh maps currently in-progress tracker items to their holder handle;
// it closes the gap between the stored World and a serialized claim. The
// function is pure: it reads no tracker, filesystem, clock, or network state.
func AccountBudgetRefusal(world World, seatID string, fresh map[string]string) (Reason, bool) {
	c := newComputer(world)
	seat := c.seatIndex(seatID)
	if seat < 0 {
		return Reason{}, false
	}
	return c.accountBudgetRefusal(seat, 1, fresh)
}

func (c *computer) accountBudgetRefusal(seat, extra int, fresh map[string]string) (Reason, bool) {
	account := c.seats[seat].Account
	tasks := c.accountSpend(account) + extra + c.freshAccountSpend(account, fresh)
	for _, b := range c.budgets[account] {
		if b.left-b.use*float64(tasks) < 0 {
			r := because(ReasonAccountBudget, map[string]float64{"window_left": b.left, "use_per_task": b.use, "active_tasks": float64(tasks)})
			r.WaitFor = b.reset.Format(time.RFC3339)
			return r, true
		}
	}
	return Reason{}, false
}

func (c *computer) freshAccountSpend(account string, fresh map[string]string) int {
	count := 0
	for itemID, handle := range fresh {
		belongs := false
		for _, seat := range c.seats {
			// A handle associated with more than one login counts for each of
			// them: the tracker item does not identify which seat holds it.
			belongs = belongs || seat.Handle == handle && seat.Account == account
		}
		if !belongs {
			continue
		}
		alreadyCounted := false
		for _, item := range c.items {
			if item.ID != itemID || item.Stage != Building && item.Stage != Rework {
				continue
			}
			holder := c.seatIndex(item.Holder)
			alreadyCounted = holder >= 0 && c.seats[holder].Handle == handle && c.seats[holder].Account == account
			if alreadyCounted {
				break
			}
		}
		if !alreadyCounted {
			count++
		}
	}
	return count
}

func hardRule(text, waitFor string, numbers map[string]float64) (Reason, bool) {
	return Reason{Code: ReasonHardRule, Numbers: numbers, Text: text, WaitFor: waitFor}, true
}

func (c *computer) seatIndex(id string) int {
	if i, ok := c.seatByID[id]; ok {
		return i
	}
	return -1
}

func (c *computer) accountSpend(account string) int {
	n := 0
	for i, seat := range c.seats {
		if seat.Account == account {
			n += c.spend[i]
		}
	}
	return n
}

func (c *computer) available() map[Verb]int {
	out := map[Verb]int{}
	for _, move := range c.duties {
		out[move.Verb]++
	}
	for seat := range c.seats {
		free := c.free(seat)
		if free == 0 || !c.localLive(seat) {
			continue
		}
		seen := map[Verb]bool{}
		for si := range c.slots {
			verb := c.slots[si].verb
			if !seen[verb] {
				if _, blocked := c.refusal(si, seat); !blocked {
					out[verb] += free
					seen[verb] = true
				}
			}
		}
	}
	return out
}

func (c *computer) freeSeats(si int) []int {
	var out []int
	for seat := range c.seats {
		if c.free(seat) > 0 && c.localLive(seat) {
			if _, blocked := c.refusal(si, seat); !blocked {
				out = append(out, seat)
			}
		}
	}
	item := c.items[c.slots[si].item]
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if c.slots[si].verb == Inspect {
			if len(item.Asked) > 0 {
				aa := slices.Contains(item.Asked, c.seats[a].id())
				if aa != slices.Contains(item.Asked, c.seats[b].id()) {
					return aa
				}
			}
			ra, rb := c.estimates.rejection(c.seats[a].id()), c.estimates.rejection(c.seats[b].id())
			if ra != rb {
				return ra > rb
			}
		}
		if c.slots[si].verb == Repair {
			ba := c.seats[a].id() == item.Holder
			if ba != (c.seats[b].id() == item.Holder) {
				return ba
			}
		}
		ra := float64(c.open[a]) / float64(max(1, c.seats[a].workers()))
		rb := float64(c.open[b]) / float64(max(1, c.seats[b].workers()))
		if ra != rb {
			return ra < rb
		}
		return c.seats[a].id() < c.seats[b].id()
	})
	return out
}

func (c *computer) assign(si, seat int) {
	s := &c.slots[si]
	s.seat = seat
	c.assigned[seat]++
	if s.verb == Build {
		c.open[seat]++
		c.spend[seat]++
	}
	if s.verb == Repair {
		old := c.seatIndex(c.items[s.item].Holder)
		if old != seat {
			if old >= 0 {
				c.open[old]--
				c.spend[old]--
			}
			c.open[seat]++
			c.spend[seat]++
		}
	}
}

func (c *computer) moves() []Move {
	out := slices.Clone(c.duties)
	for _, s := range c.slots {
		if s.seat < 0 {
			continue
		}
		item := c.items[s.item]
		reason := because(ReasonOrder, map[string]float64{"remaining_hours": s.remaining, "index": s.index, "priority": float64(s.priority)})
		if !item.Since.IsZero() {
			reason.Numbers["waiting_hours"] = c.world.Now.Sub(item.Since).Hours()
		} else if !item.OpenedAt.IsZero() {
			reason.Numbers["opened_hours"] = c.world.Now.Sub(item.OpenedAt).Hours()
		}
		if s.verb == Inspect {
			if rate := c.estimates.rejection(c.seats[s.seat].id()); rate >= 0 {
				reason.Numbers["reviewer_rejection_rate"] = rate
			}
			reason.Numbers["open_builds"] = float64(c.open[s.seat])
		}
		if s.verb == Inspect && len(item.Asked) > 0 && !slices.Contains(item.Asked, c.seats[s.seat].id()) {
			reason.Text = "every requested reviewer is offline"
			for _, asked := range item.Asked {
				if at := c.seatIndex(asked); at >= 0 && c.seats[at].live() {
					reason.Text = "every requested reviewer is offline or already accounted for"
					break
				}
			}
		}
		if s.verb == Repair && c.seats[s.seat].id() == item.Holder {
			reason = because(ReasonBuilder, reason.Numbers)
		}
		out = append(out, Move{Seat: c.seats[s.seat].id(), Verb: s.verb, Item: item.ID, Because: reason})
	}
	for _, item := range c.items {
		if item.Stage == Rework && item.ExternalAuthor != "" {
			out = append(out, Move{Verb: Wait, Item: item.ID, Because: c.stageReason(item)})
		}
	}
	for seat := range c.seats {
		if c.localLive(seat) && c.free(seat) > 0 {
			out = append(out, Move{Seat: c.seats[seat].id(), Verb: Wait, Because: c.waitReason(seat)})
		}
	}
	return out
}

func (c *computer) waitReason(seat int) Reason {
	for i, s := range c.slots {
		if s.seat < 0 {
			if reason, blocked := c.refusal(i, seat); blocked {
				return reason
			}
		}
	}
	r := because(ReasonNothingReady, map[string]float64{"free_workers": float64(c.free(seat))})
	r.WaitFor = "a new item or the result of a review"
	return r
}

func (c *computer) stages(available map[Verb]int) []StagePlan {
	open := map[Stage]int{}
	blocked := 0
	for _, item := range c.items {
		stage := item.Stage
		if item.Parked {
			stage = Parked
		}
		open[stage]++
		if stage == Ready && len(item.Blockers) != 0 {
			blocked++
		}
	}
	return []StagePlan{
		{Stage: Building, Open: open[Ready] + open[Backlog] + open[Building], Ready: open[Ready] - blocked, Blocked: blocked, Backlog: open[Backlog], Available: available[Build], Admission: OpenBuildsPerWorker},
		{Stage: Review, Open: open[Review], Ready: open[Review], Available: available[Inspect]},
		{Stage: Merge, Open: open[Merge]},
		{Stage: Rework, Open: open[Rework], Ready: open[Rework], Available: available[Repair]},
		{Stage: Owner, Open: open[Owner]},
		{Stage: Merged, Open: open[Merged] + c.pending, Available: available[Release]},
		{Stage: Parked, Open: open[Parked]},
	}
}

func (c *computer) constraint(available map[Verb]int) string {
	waits, open := map[Stage]float64{}, map[Stage]int{}
	if c.pending > 0 {
		open[Merged] = c.pending
		waits[Merged] = c.estimates.end.value(.57)
		c.noteStartingEstimate("release", SizeUnknown, c.estimates.end.n)
	}
	ready, blocked := 0, 0
	for _, item := range c.items {
		stage := item.Stage
		if item.Parked || stage == Parked || stage == Released {
			continue
		}
		switch stage {
		case Ready:
			stage = Building
			if len(item.Blockers) == 0 {
				ready++
			} else {
				blocked++
			}
		case Backlog:
			stage = Building
		}
		hours := c.remaining(item)
		if stage == Merged {
			hours = c.estimates.end.value(.57)
		}
		waits[stage] += hours
		open[stage]++
	}
	best := Released
	for _, stage := range []Stage{Building, Review, Merge, Rework, Owner, Merged} {
		if open[stage] > 0 {
			best = stage
			break
		}
	}
	if best == Released {
		return constraintText(Building, 0, 0, 0)
	}
	for _, stage := range []Stage{Building, Review, Merge, Rework, Owner, Merged} {
		if open[stage] > 0 && waits[stage] > waits[best] {
			best = stage
		}
	}
	free := available[map[Stage]Verb{Building: Build, Review: Inspect, Rework: Repair}[best]]
	backlog := 0
	for _, item := range c.items {
		if item.Stage == Backlog && !item.Parked {
			backlog++
		}
	}
	if best == Building && (blocked != 0 || backlog != 0) {
		return constraintTextReady(best, waits[best], ready, blocked, backlog, free)
	}
	return constraintText(best, waits[best], open[best], free)
}

func (c *computer) noteEstimateTimes(item Item) {
	z := sizeOf(item.Class)
	size := [...]Size{Small, Medium, Large}[z]
	reviewSamples := c.estimates.review[z].n
	if item.reviews() >= 2 {
		reviewSamples = c.estimates.twoDuration[z].n
	}
	switch item.Stage {
	case Merge, Merged:
		// Only the release estimate contributes to delivery after approval.
	case Review, Rework:
		c.noteStartingEstimate("review", size, reviewSamples)
		c.noteStartingEstimate("repair", size, c.estimates.repair[z].n)
	default:
		c.noteStartingEstimate("build", size, c.estimates.build[z].n)
		c.noteStartingEstimate("review", size, reviewSamples)
		c.noteStartingEstimate("repair", size, c.estimates.repair[z].n)
	}
	first, later := c.estimates.first[z], c.estimates.later[z]
	if item.reviews() >= 2 {
		first, later = c.estimates.twoFirst[z], c.estimates.twoLater[z]
	}
	switch {
	case item.Stage == Rework, item.Stage == Review && item.Round > 1:
		c.noteStartingEstimate("review_pass", size, later.n)
	case item.Stage != Merge && item.Stage != Merged && item.Stage != Owner:
		c.noteStartingEstimate("review_pass", size, first.n)
		c.noteStartingEstimate("review_pass", size, later.n)
	}
	c.noteStartingEstimate("release", SizeUnknown, c.estimates.end.n)
}

func (c *computer) noteStartingEstimate(kind string, size Size, samples int) {
	if samples >= 5 {
		return
	}
	if c.starting == nil {
		c.starting = map[string]map[Size]int{}
	}
	if c.starting[kind] == nil {
		c.starting[kind] = map[Size]int{}
	}
	if previous, ok := c.starting[kind][size]; ok && previous <= samples {
		return
	}
	c.starting[kind][size] = samples
}

func (c *computer) discloseStartingValues() {
	for _, kind := range []string{"build", "review", "repair", "release", "review_pass"} {
		groups := c.starting[kind]
		if len(groups) == 0 {
			continue
		}
		field, noun := kind+"_time", kind+"s"
		if kind == "review_pass" {
			field, noun = "review_pass_rate", "reviews"
		}
		sampleSet := map[int]bool{}
		for _, samples := range groups {
			sampleSet[samples] = true
		}
		sampleCounts := make([]int, 0, len(sampleSet))
		for samples := range sampleSet {
			sampleCounts = append(sampleCounts, samples)
		}
		sort.Ints(sampleCounts)
		var counts []string
		for _, samples := range sampleCounts {
			var sizes []string
			for _, size := range [...]Size{Small, Medium, Large, SizeUnknown} {
				if n, ok := groups[size]; ok && n == samples {
					sizes = append(sizes, string(size))
				}
			}
			count := fmt.Sprintf("%d of 5 measured %s", samples, noun)
			if len(groups) > 1 {
				count += " (" + strings.Join(sizes, ", ") + ")"
			}
			counts = append(counts, count)
		}
		c.unknown(field, "", "", "starting values: "+strings.Join(counts, "; "))
	}
}

func (c *computer) unknown(field, item, seat, effect string) {
	key := strings.Join([]string{field, item, seat, effect}, "\x00")
	c.unknowns[key] = Unknown{Field: field, Item: item, Seat: seat, Effect: effect}
}
