package board

import (
	"cmp"
	"errors"
	"maps"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/route"
	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/usage/taskcost"
)

// RouteSchema names the JSON contract of the model advice for one ready task.
const RouteSchema = "amq/board-route/v1"

// RouteOptions are the terms of the ranking that no record supplies.
type RouteOptions struct {
	Since time.Duration
	// Gamma is the clean deliveries that one USD is worth.
	Gamma          float64
	StartupMinutes float64
	// ReservePercent is the share of each plan window that one task is
	// expected to use.
	ReservePercent float64
}

// RouteReport ranks the models of the live seats for one ready task. It is
// advice: nothing is assigned or reserved.
type RouteReport struct {
	Schema         string       `json:"schema"`
	PublishedAt    time.Time    `json:"published_at"`
	TaskID         string       `json:"task_id"`
	Class          string       `json:"class"`
	Window         ModelsWindow `json:"window"`
	Gamma          float64      `json:"gamma"`
	StartupMinutes float64      `json:"startup_minutes"`
	ReservePercent float64      `json:"reserve_percent"`
	// OtherReady counts the ready tasks that compete for the same accounts.
	OtherReady int `json:"other_ready"`
	// Unattributed and Unclassified count tasks that are in no estimate:
	// their model, or the issue type of their bead, is unknown.
	Unattributed int              `json:"unattributed"`
	Unclassified int              `json:"unclassified"`
	Recommended  *route.Candidate `json:"recommended"`
	Candidates   []route.Row      `json:"candidates"`
	Accounts     []RouteAccount   `json:"accounts"`
}

// RouteAccount is the capacity of one candidate account and the gains that
// price it. LeftPercent and Quanta are nil when a limit has no current reading.
type RouteAccount struct {
	Account     string       `json:"account"`
	LeftPercent *float64     `json:"left_percent"`
	Quanta      *int         `json:"quanta"`
	Gains       []route.Gain `json:"gains"`
}

// RouteReport advises on beadID from the published snapshot alone.
func (s Snapshot) RouteReport(cfg Config, fresh Freshness, now time.Time, beadID string, opts RouteOptions) (RouteReport, error) {
	observed := s.SourceObservedAt(fresh)
	if observed.IsZero() {
		return RouteReport{}, errors.New("no published snapshot")
	}
	if err := s.EvidenceError(); err != nil {
		return RouteReport{}, err
	}
	s = s.publicPictureView()
	m := s.ProjectSummary(cfg, now, "", fresh)
	classes := beadClasses(m)
	others, err := routeTasks(m, classes, beadID)
	if err != nil {
		return RouteReport{}, err
	}
	history, err := s.ModelHistory(observed.Add(-opts.Since), observed)
	if err != nil {
		return RouteReport{}, err
	}
	report := RouteReport{
		Schema: RouteSchema, PublishedAt: s.PublishedAt.UTC(), TaskID: beadID, Class: classes[beadID],
		Window: history.Report.Window, Gamma: opts.Gamma, StartupMinutes: opts.StartupMinutes, ReservePercent: opts.ReservePercent,
		OtherReady: len(others), Accounts: []RouteAccount{},
	}
	attribution := s.newModelAttributionContext()
	in := route.Input{
		Task: route.Task{ID: beadID, Class: report.Class}, Others: others, Quanta: map[string]int{},
		Gamma: opts.Gamma, StartupMinutes: opts.StartupMinutes,
	}
	for _, outcome := range s.routeOutcomes(history, attribution) {
		if outcome.Model == "" {
			report.Unattributed++
			continue
		}
		if outcome.Class = classes[outcome.task]; outcome.Class == "" {
			report.Unclassified++
			continue
		}
		in.Outcomes = append(in.Outcomes, outcome.Outcome)
	}
	in.Candidates = s.routeCandidates(m, attribution, observed)
	left := map[string]float64{}
	if m.Usage != nil {
		for _, account := range m.Usage.Accounts {
			if percent, known := accountLeftPercent(account, now); known {
				key := publicAccountUsageKey(m.labelKey, account)
				left[key] = percent
				// The margin keeps 0.3 / 0.1 at 3 tasks in binary fractions.
				in.Quanta[key] = int(math.Floor(percent/opts.ReservePercent + 1e-9))
			}
		}
	}
	result := route.Rank(in)
	report.Candidates = result.Rows
	if len(result.Rows) > 0 && result.Rows[0].Eligible() {
		report.Recommended = &result.Rows[0].Candidate
	}
	seen := map[string]bool{}
	for _, row := range result.Rows {
		if row.Account == "" || seen[row.Account] {
			continue
		}
		seen[row.Account] = true
		account := RouteAccount{Account: row.Account, Quanta: row.Quanta, Gains: result.Gains[row.Account]}
		if account.Gains == nil {
			account.Gains = []route.Gain{}
		}
		if percent, known := left[row.Account]; known {
			account.LeftPercent = &percent
		}
		report.Accounts = append(report.Accounts, account)
	}
	sort.Slice(report.Accounts, func(i, j int) bool { return report.Accounts[i].Account < report.Accounts[j].Account })
	return report, nil
}

// beadClasses maps each bead to its issue type. A bead that its source still
// reports wins over an old copy in the history.
func beadClasses(m Model) map[string]string {
	classes := map[string]string{}
	add := func(cards []Card) {
		for _, card := range cards {
			for _, item := range card.Items {
				if class := evidenceValue(item, "issue_type"); class != "" && item.Ref.Kind == RefBead {
					classes[item.Ref.ID] = class
				}
			}
		}
	}
	add(m.Historical)
	for _, column := range m.Columns {
		add(column.Cards)
	}
	return classes
}

// routeTasks checks that beadID is ready and returns the other ready tasks. A
// task is ready when its bead is open, unassigned and unblocked, and is not an
// epic or another parent.
func routeTasks(m Model, classes map[string]string, beadID string) ([]route.Task, error) {
	parents := knownParents(m.Columns)
	var target *Card
	var others []route.Task
	ready := false
	for _, column := range m.Columns {
		for i := range column.Cards {
			card := &column.Cards[i]
			id := cardBeadID(*card)
			if id == "" {
				continue
			}
			open := card.Items[0].State == StateOpenUnowned && !isEpic(*card) && !isKnownParent(*card, parents)
			if id == beadID {
				target, ready = card, open
			} else if open {
				others = append(others, route.Task{ID: id, Class: classes[id]})
			}
		}
	}
	switch {
	case target == nil:
		return nil, exitcode.NotFoundError("no open bead %q in the published snapshot", beadID)
	case isEpic(*target) || isKnownParent(*target, parents):
		return nil, exitcode.ActionRequiredError("%s is not ready: it is a parent of other beads", beadID)
	case !ready:
		return nil, exitcode.ActionRequiredError("%s is not ready: %s", beadID, clean(target.Reason.Text))
	case classes[beadID] == "":
		return nil, exitcode.ActionRequiredError("%s has no issue type, so it has no task class", beadID)
	}
	return others, nil
}

type routeOutcome struct {
	route.Outcome
	task string
}

// routeOutcomes lists the delivered tasks of the window and the assignments
// that ended without a delivery. A task that waits for its final verdict stays
// in the list as pending.
func (s Snapshot) routeOutcomes(history ModelHistory, attribution modelAttributionContext) []routeOutcome {
	index, intervals := newModelCostEventIndex(s.Messages), modelCostIntervalCache{}
	minutes := func(work workClaim) *float64 {
		worked := intervals.forTask(index, work.seat, work.taskID)
		if index.isBad(modelCostTaskKey{root: work.seat.root, id: work.taskID}, work.seat) || !worked.Valid || worked.StartUnknown || worked.EndUnknown ||
			len(worked.Spans) == 0 || slices.Contains(worked.Exclusive, false) {
			return nil
		}
		var total time.Duration
		for _, span := range worked.Spans {
			total += span.End.Sub(span.Start)
		}
		value := total.Minutes()
		return &value
	}
	abandoned := s.abandonedWork(history.Report.Window)
	var outcomes []routeOutcome
	for _, task := range history.Tasks {
		if task.DeliveredAt == nil {
			continue
		}
		settled := modelTaskSettled(task)
		inWindow := modelTimeInWindow(*task.DeliveredAt, history.Report.Window)
		outcome := routeOutcome{task: task.Task, Outcome: route.Outcome{
			Model: routeModel(ModelAttribution{Model: task.Model, Status: task.ModelStatus}), Matured: settled,
			Clean: settled && task.FirstVerdict != nil && *task.FirstVerdict == "pass",
		}}
		if seat, found := index.seatInTask(modelCostTaskKey{root: task.seatRoot, id: task.Task}, task.Seat); found {
			work := workClaim{seat: seat, taskID: task.Task}
			outcome.Minutes = minutes(work)
			if settled || inWindow {
				// One seat's work on one task is one outcome. A delivery that
				// the requester withdrew before its final verdict is a miss.
				outcome.Matured = settled || abandoned[work].finished.After(*task.DeliveredAt)
				delete(abandoned, work)
			}
		}
		if !inWindow {
			continue
		}
		if task.Cost.Status == taskcost.StatusOK {
			outcome.CostUSD = task.Cost.USD
		}
		outcomes = append(outcomes, outcome)
	}
	// Map order must not reach the rounding of a mean.
	ended := slices.SortedFunc(maps.Keys(abandoned), func(a, b workClaim) int {
		return cmp.Or(cmp.Compare(a.taskID, b.taskID), cmp.Compare(a.seat.root, b.seat.root),
			cmp.Compare(a.seat.seat.Session, b.seat.seat.Session), cmp.Compare(a.seat.seat.Handle, b.seat.seat.Handle))
	})
	for _, work := range ended {
		outcomes = append(outcomes, routeOutcome{task: work.taskID, Outcome: route.Outcome{
			Model:   routeModel(s.modelAtWithContext(attribution, work.seat.seat, abandoned[work].opened)),
			Matured: true, Minutes: minutes(work),
		}})
	}
	return outcomes
}

func routeModel(attribution ModelAttribution) string {
	return publicTaskModel(NormalizeModelID(attribution.usableModel()))
}

type routeAssignment struct{ opened, finished time.Time }

// abandonedWork finds the assignments that their requester finished as
// withdrawn or wontfix in the window. The last one of a seat stands for all of
// that seat's work on the task.
func (s Snapshot) abandonedWork(window ModelsWindow) map[workClaim]routeAssignment {
	type assignment struct {
		work   workClaim
		opened time.Time
	}
	assignments := map[modelCostMessageKey]assignment{}
	tasks := map[modelCostMessageKey]modelCostTaskKey{}
	for _, message := range s.Messages {
		event, _, kind, valid := modelCostEvent(message)
		root := modelCostMessageRoot(message)
		seats := modelCostRecipientSeats(message, root)
		if message.Kind != format.KindTodo || message.ID == "" || !valid || kind != modelCostRecordOpens || len(seats) != 1 {
			continue
		}
		key := modelCostMessageKey{root: root, id: message.ID}
		assignments[key] = assignment{work: workClaim{seat: seats[0], taskID: event.ID}, opened: event.At}
		tasks[key] = modelCostTaskKey{root: root, id: event.ID}
	}
	abandoned := map[workClaim]routeAssignment{}
	for _, message := range s.Messages {
		outcome, _ := message.Context[format.DispatchFinish].(string)
		if outcome != "withdrawn" && outcome != "wontfix" {
			continue
		}
		event, _, _, valid := modelCostDispatchClose(message, tasks)
		if !valid || !modelTimeInWindow(event.At, window) {
			continue
		}
		for _, ref := range message.Refs {
			assigned, found := assignments[modelCostMessageKey{root: modelCostMessageRoot(message), id: ref}]
			if found && event.At.After(abandoned[assigned.work].finished) {
				abandoned[assigned.work] = routeAssignment{opened: assigned.opened, finished: event.At}
			}
		}
	}
	return abandoned
}

// routeCandidates lists each model that a live builder seat runs, with the
// account that the seat's recorded usage names.
func (s Snapshot) routeCandidates(m Model, attribution modelAttributionContext, observed time.Time) []route.Candidate {
	accounts := map[usage.RosterKey][]AccountUsage{}
	if m.Usage != nil {
		for _, account := range m.Usage.Accounts {
			if account.Unattributed {
				continue
			}
			for _, worker := range account.Workers {
				seat := usage.RosterKey{Session: worker.Session, Handle: worker.Handle}
				accounts[seat] = append(accounts[seat], account)
			}
		}
	}
	var candidates []route.Candidate
	for _, station := range m.Stations {
		if station.State == StationOff || station.Role == "reviewer" || station.Role != "" && !teamCoder(station.Role) {
			continue
		}
		seat := usage.RosterKey{Session: station.Session, Handle: station.Handle}
		candidate := route.Candidate{Model: s.liveModel(attribution, seat, observed)}
		if candidate.Model == "" {
			continue
		}
		paying := accounts[seat]
		if len(paying) > 1 {
			// A seat that changed its login keeps usage on the old account.
			paying = slices.DeleteFunc(slices.Clone(paying), func(a AccountUsage) bool { return !activeAccount(a) })
		}
		if len(paying) == 1 {
			candidate.Account = publicAccountUsageKey(m.labelKey, paying[0])
		}
		if !slices.Contains(candidates, candidate) {
			candidates = append(candidates, candidate)
		}
	}
	return candidates
}

// accountLeftPercent is the smallest share left in any plan window or cap of
// an account. It is unknown when one of them has no current reading.
func accountLeftPercent(account AccountUsage, now time.Time) (float64, bool) {
	left, measured := 100.0, false
	for _, limit := range account.Limits {
		if reachedLimitInForce(limit, now) {
			return 0, true
		}
	}
	for i := range account.Limits {
		limit := &account.Limits[i]
		if limit.Kind != "window" && limit.Kind != "cap" {
			continue
		}
		used, ok := nearCapUsedPercent(limit)
		if !ok || !capFresh(limit, now) {
			return 0, false
		}
		left, measured = min(left, nearCapLeftPercent(limit, used)), true
	}
	return max(0, left), measured
}
