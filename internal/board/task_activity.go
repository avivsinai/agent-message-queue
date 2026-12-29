package board

import (
	"errors"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
	"github.com/avivsinai/agent-message-queue/usage/taskcost"
)

// TasksSchema names the JSON contract of the per-task activity and history export.
const TasksSchema = "amq/board-tasks/v1"

const (
	// DefaultTasksWindow is the default lookback for finished task history.
	DefaultTasksWindow = 14 * 24 * time.Hour
	// DefaultTasksLimit is the default maximum number of historical tasks emitted.
	DefaultTasksLimit = 100
	// MaxTasksLimit bounds historical task export size.
	MaxTasksLimit = 500
	// MaxActiveTasks bounds live active task export size.
	MaxActiveTasks = 256

	taskActivityReasonUnowned          = "unowned"
	taskActivityReasonAmbiguousSeat    = "ambiguous_seat"
	taskActivityReasonUsageUnavailable = "usage_history_unavailable"
)

// TaskActivityOptions bounds the per-task activity projection.
type TaskActivityOptions struct {
	Since time.Duration
	Limit int
}

// TaskActivityWindow bounds historical task completion times.
type TaskActivityWindow struct {
	Duration string    `json:"duration"`
	Since    time.Time `json:"since"`
	Until    time.Time `json:"until"`
}

// TaskActivityCoverage reports freshness, source completeness, and truncation.
type TaskActivityCoverage struct {
	HistoryComplete  bool `json:"history_complete"`
	UsageComplete    bool `json:"usage_complete"`
	BeadsPresent     bool `json:"beads_present"`
	ActiveTotal      int  `json:"active_total"`
	ActiveTruncated  bool `json:"active_truncated,omitempty"`
	HistoryTotal     int  `json:"history_total"`
	HistoryTruncated bool `json:"history_truncated,omitempty"`
}

// TaskOwner identifies one safe public seat or human owner on a task.
type TaskOwner struct {
	Session string `json:"session,omitempty"`
	Handle  string `json:"handle"`
	Kind    string `json:"kind,omitempty"`
}

// ActiveTaskActivity is one live task currently active on the board.
// Token and USD figures are in-flight lower bounds and stay nil whenever
// exclusivity or usage evidence cannot prove attribution.
type ActiveTaskActivity struct {
	CardID         string               `json:"card_id"`
	BeadID         string               `json:"bead_id,omitempty"`
	Title          string               `json:"title"`
	Stage          string               `json:"stage"`
	Owners         []TaskOwner          `json:"owners"`
	Model          string               `json:"model,omitempty"`
	StartedAt      *time.Time           `json:"started_at,omitempty"`
	ElapsedSeconds *float64             `json:"elapsed_seconds,omitempty"`
	Exclusive      bool                 `json:"exclusive"`
	InFlight       bool                 `json:"in_flight"`
	Tokens         *taskcost.TokenUsage `json:"tokens,omitempty"`
	USD            *float64             `json:"usd,omitempty"`
	CostKind       string               `json:"cost_kind,omitempty"`
	TokenStatus    string               `json:"token_status"`
	CostStatus     string               `json:"cost_status"`
	Reason         string               `json:"reason,omitempty"`
}

// HistoryTaskActivity is one finished task within the window: a card that is
// done with a recorded close time, or a delivered task with a final verdict.
type HistoryTaskActivity struct {
	CardID        string               `json:"card_id"`
	BeadID        string               `json:"bead_id,omitempty"`
	Title         string               `json:"title"`
	Outcome       string               `json:"outcome"`
	Owners        []TaskOwner          `json:"owners"`
	Model         string               `json:"model,omitempty"`
	StartedAt     *time.Time           `json:"started_at,omitempty"`
	CompletedAt   time.Time            `json:"completed_at"`
	ActiveSeconds *float64             `json:"active_seconds,omitempty"`
	WallSeconds   *float64             `json:"wall_seconds,omitempty"`
	Exclusive     bool                 `json:"exclusive"`
	Tokens        *taskcost.TokenUsage `json:"tokens,omitempty"`
	USD           *float64             `json:"usd,omitempty"`
	CostKind      string               `json:"cost_kind,omitempty"`
	TokenStatus   string               `json:"token_status"`
	CostStatus    string               `json:"cost_status"`
	Reason        string               `json:"reason,omitempty"`
}

// TaskActivityReport is the machine-readable JSON contract for live and
// historical per-task activity.
type TaskActivityReport struct {
	Schema             string                `json:"schema"`
	GeneratedAt        time.Time             `json:"generated_at"`
	PublishedAt        time.Time             `json:"published_at"`
	SnapshotAgeSeconds float64               `json:"snapshot_age_seconds"`
	Stale              bool                  `json:"stale"`
	Project            string                `json:"project,omitempty"`
	Window             TaskActivityWindow    `json:"window"`
	Coverage           TaskActivityCoverage  `json:"coverage"`
	Active             []ActiveTaskActivity  `json:"active"`
	History            []HistoryTaskActivity `json:"history"`
}

func normalizeTaskActivityOptions(opts TaskActivityOptions) (TaskActivityOptions, error) {
	if opts.Since == 0 {
		opts.Since = DefaultTasksWindow
	}
	if opts.Since < 0 {
		return TaskActivityOptions{}, errors.New("invalid tasks window")
	}
	if opts.Limit == 0 {
		opts.Limit = DefaultTasksLimit
	}
	if opts.Limit < 1 || opts.Limit > MaxTasksLimit {
		return TaskActivityOptions{}, errors.New("invalid tasks limit")
	}
	return opts, nil
}

// taskActivityRow is one exported task before its usage is measured. The
// history filter and the report both read these rows, so the usage that is
// read is the usage that is charged.
type taskActivityRow struct {
	card *Card
	task *ModelTask // the settled model task of this row, if any

	seat      usage.RosterKey
	stage     string
	model     string
	start     time.Time
	completed time.Time // zero while the task is active
	spans     []taskcost.Span
	// recorded says that spans are AMQ work intervals, not one tracker span.
	recorded bool
	// reason says why the spans cannot be charged to this task alone; it is
	// empty when the seat worked on nothing else in them.
	reason string
}

type occupiedSpan struct {
	cardID string
	root   string
	span   taskcost.Span // a zero bound is unknown or still open
}

// workClaim names the AMQ work of one task on one seat. One row charges it.
type workClaim struct {
	seat   modelCostSeatKey
	taskID string
}

type taskActivityPlan struct {
	model       Model
	history     ModelHistory
	observed    time.Time
	since       time.Time
	mapping     map[usage.SessionRef]usage.RosterKey
	attribution modelAttributionContext

	index        modelCostEventIndex
	intervals    modelCostIntervalCache
	open         map[modelCostSeatKey]map[string]taskcost.OpenInterval
	eventKeys    map[usage.RosterKey][]modelCostSeatKey
	byHandle     map[string][]usage.RosterKey
	sessionRoots map[string]string // empty after conflicting current root evidence
	occupied     map[usage.RosterKey][]occupiedSpan

	tasks    map[string][]*ModelTask // by task ID; equal IDs of two sessions stay apart
	consumed map[modelTaskKey]bool
	claimed  map[workClaim]bool

	active, finished []taskActivityRow
}

// planTaskActivity selects the active and finished tasks and the work spans
// of each. An active card takes its model task first, so a task is in one
// list only.
func (s Snapshot) planTaskActivity(cfg Config, fresh Freshness, now, observed time.Time, opts TaskActivityOptions) (*taskActivityPlan, error) {
	p := &taskActivityPlan{
		model: s.ProjectSummary(cfg, now, "", fresh), observed: observed.UTC(), since: observed.Add(-opts.Since).UTC(),
		mapping: UsageMapping(s.nativeConversations()), attribution: s.publishedAttribution(),
		index: newModelCostEventIndex(s.Messages), intervals: modelCostIntervalCache{},
		open: map[modelCostSeatKey]map[string]taskcost.OpenInterval{}, eventKeys: map[usage.RosterKey][]modelCostSeatKey{},
		byHandle: map[string][]usage.RosterKey{}, sessionRoots: map[string]string{}, occupied: map[usage.RosterKey][]occupiedSpan{},
		tasks: map[string][]*ModelTask{}, consumed: map[modelTaskKey]bool{}, claimed: map[workClaim]bool{},
	}
	var err error
	if p.history, err = s.modelHistoryEvents(p.since, p.observed); err != nil {
		return nil, err
	}
	h := &p.history
	h.Tasks, h.Findings, h.reviewCycles = s.projectAttributedEvents(h.events, h.Report.Window, h.Report.Window.Covered, p.attribution)
	for i := range h.Tasks {
		task := &h.Tasks[i]
		p.tasks[task.Task] = append(p.tasks[task.Task], task)
	}
	p.indexSeats(s)

	active, historical := p.cards()
	for _, row := range active {
		p.planActive(s, &row)
		p.active = append(p.active, row)
	}
	for _, card := range historical {
		if row, ok := p.planFinished(s, card); ok {
			p.finished = append(p.finished, row)
		}
	}
	for i := range h.Tasks {
		task := &h.Tasks[i]
		if !modelTaskSettled(*task) || task.SettledAt == nil || p.consumed[task.key] || !p.inWindow(*task.SettledAt) {
			continue
		}
		row := taskActivityRow{task: task, completed: task.SettledAt.UTC()}
		p.measureTask(&row)
		p.finished = append(p.finished, row)
	}
	return p, nil
}

func (p *taskActivityPlan) inWindow(at time.Time) bool {
	return !at.Before(p.since) && !at.After(p.observed)
}

// taskActivityRoot compares physical queue roots. An unreadable root is
// unknown, not evidence that it belongs to another queue.
func taskActivityRoot(path string) string {
	root, err := canonicalRootPath(path)
	if err != nil {
		return ""
	}
	return root
}

// indexSeats lists the AMQ event roots of each seat and the known sessions of
// each handle. A setup declares each handle in the base root too; that mailbox
// is a seat beside a session only when an agent used it.
func (p *taskActivityPlan) indexSeats(s Snapshot) {
	addRoot := func(session, root string) {
		if root == "" {
			p.sessionRoots[session] = ""
			return
		}
		if previous, found := p.sessionRoots[session]; found && previous != root {
			p.sessionRoots[session] = ""
			return
		}
		p.sessionRoots[session] = root
	}
	for _, result := range s.Input.Results {
		base := s.BaseRoot
		if result.Result.AMQ != nil && result.Result.AMQ.BaseRoot != "" {
			base = result.Result.AMQ.BaseRoot
		}
		canonicalBase := taskActivityRoot(base)
		addRoot("", canonicalBase)
		declared := map[string]bool{}
		if result.Result.AMQ != nil {
			for _, session := range result.Result.AMQ.Sessions {
				root := canonicalBase
				if session.Path != "" {
					root = taskActivityRoot(session.Path)
				} else if session.Name != "" && canonicalBase != "" {
					root = filepath.Join(canonicalBase, session.Name)
				}
				addRoot(session.Name, root)
				declared[session.Name] = true
			}
		}
		for _, entry := range result.Result.Roster {
			if declared[entry.Session] {
				continue
			}
			root := canonicalBase
			if entry.Session != "" && canonicalBase != "" {
				root = filepath.Join(canonicalBase, entry.Session)
			}
			addRoot(entry.Session, root)
		}
	}
	for key, events := range p.index.events {
		p.eventKeys[key.seat] = append(p.eventKeys[key.seat], key)
		p.open[key] = taskcost.OpenIntervalsByTask(events, p.observed)
	}
	for _, keys := range p.eventKeys {
		sort.Slice(keys, func(i, j int) bool { return keys[i].root < keys[j].root })
	}
	add := func(seat usage.RosterKey) {
		if seat.Handle != "" && !slices.Contains(p.byHandle[seat.Handle], seat) {
			p.byHandle[seat.Handle] = append(p.byHandle[seat.Handle], seat)
		}
	}
	for _, ref := range mappedSessionRefs(p.mapping) {
		add(p.mapping[ref])
	}
	var unused []usage.RosterKey
	for _, result := range s.Input.Results {
		for _, entry := range result.Result.Roster {
			seat := usage.RosterKey{Session: entry.Session, Handle: entry.Handle}
			if seat.Session == "" && entry.StartedAt.IsZero() && len(p.eventKeys[seat]) == 0 {
				unused = append(unused, seat)
				continue
			}
			add(seat)
		}
	}
	for _, seat := range unused {
		if len(p.byHandle[seat.Handle]) == 0 {
			add(seat)
		}
	}
}

// cards returns the active cards and the historical ones. After a tracker
// database moves, its old copy of a task stays as a card that is no longer
// reported; only the reported card stands for the task. Every card that can
// have used a seat is recorded as contesting it.
func (p *taskActivityPlan) cards() (active []taskActivityRow, historical []*Card) {
	reported := map[string]bool{}
	for i := range p.model.Columns {
		column := &p.model.Columns[i]
		for j := range column.Cards {
			card := &column.Cards[j]
			reported[cardBeadID(*card)] = true
			if column.ID == ColumnInFlight || column.ID == ColumnBlocked || column.ID == ColumnWaiting {
				row := taskActivityRow{card: card, stage: activeCardStage(*card, column.ID)}
				active = append(active, row)
				p.occupy(card, isWorkingStage(row.stage))
			} else if !recordedStart(card).IsZero() {
				p.occupy(card, false)
			}
		}
	}
	for i := range p.model.Historical {
		if card := &p.model.Historical[i]; card.current {
			reported[cardBeadID(*card)] = true
		}
	}
	delete(reported, "")
	for i := range p.model.Historical {
		card := &p.model.Historical[i]
		if !card.current && card.HistoryStatus == "not reported" {
			p.occupy(card, false)
			continue
		}
		if card.current || !reported[cardBeadID(*card)] {
			historical = append(historical, card)
			p.occupy(card, false)
		}
	}
	return active, historical
}

// occupy records when a card can have used each seat that can own it. An
// unknown start or end stays open, so it contests every span it can reach.
func (p *taskActivityPlan) occupy(card *Card, working bool) {
	item := card.Items[0]
	span := taskcost.Span{Start: recordedStart(card)}
	switch closed := closeTime(item); {
	case working:
	case !closed.IsZero():
		span.End = closed
	case card.Historical && !card.current:
		// The source reported the task as open until this observation.
		span.End = card.SourceObservedAt
	case evidenceValue(item, "status") == "in_progress":
		// Blocked by another task while its own status is still in progress:
		// no source records when the work stopped.
	default:
		span.End = item.Reason.Since
	}
	seats, _ := p.cardSeats(card)
	for _, seat := range seats {
		p.occupied[seat] = append(p.occupied[seat], occupiedSpan{cardID: card.ID, root: p.sessionRoots[seat.Session], span: span})
	}
}

// cardSeat is the one agent seat that owns a card, or the reason why no single
// seat does.
func (p *taskActivityPlan) cardSeat(card *Card) (usage.RosterKey, string) {
	seats, reason := p.cardSeats(card)
	if reason != "" {
		return usage.RosterKey{}, reason
	}
	return seats[0], ""
}

// cardSeats lists the agent seats that can own a card. A handle that exists in
// more than one session names one seat only when the AMQ work records of this
// task do.
func (p *taskActivityPlan) cardSeats(card *Card) (seats []usage.RosterKey, reason string) {
	for _, owner := range card.Owners {
		if owner.Kind != OwnerAgent || owner.Handle == "" {
			continue
		}
		candidates := []usage.RosterKey{{Session: owner.Session, Handle: owner.Handle}}
		if known := p.byHandle[owner.Handle]; owner.Session == "" && len(known) > 0 {
			candidates = known
		}
		if len(candidates) > 1 {
			worked := slices.DeleteFunc(slices.Clone(candidates), func(seat usage.RosterKey) bool {
				return !p.workOf(seat, cardTaskID(card)).found()
			})
			if len(worked) == 1 {
				candidates = worked
			} else {
				reason = taskActivityReasonAmbiguousSeat
			}
		}
		for _, seat := range candidates {
			if !slices.Contains(seats, seat) {
				seats = append(seats, seat)
			}
		}
	}
	switch {
	case len(seats) == 0:
		reason = taskActivityReasonUnowned
	case len(seats) > 1 && reason == "":
		reason = taskcost.ReasonNotExclusive
	}
	return seats, reason
}

// taskWork is the AMQ work record of one task on one seat.
type taskWork struct {
	taskcost.IntervalResult
	claim   workClaim
	open    *taskcost.OpenInterval
	bad     bool // the records conflict, or another row charges this work
	outside bool // this task has work at another root; tracker time cannot replace it
}

func (w taskWork) found() bool { return w.open != nil || len(w.Spans) > 0 }

func (p *taskActivityPlan) workOf(seat usage.RosterKey, taskID string) taskWork {
	root := p.sessionRoots[seat.Session]
	if root == "" {
		return taskWork{}
	}
	var work taskWork
	for _, key := range p.eventKeys[seat] {
		next := p.workAt(key, taskID)
		if taskActivityRoot(key.root) != root {
			work.outside = work.outside || next.found()
			continue
		}
		if next.open != nil {
			return next
		}
		if !work.found() {
			work = next
		}
	}
	return work
}

func (p *taskActivityPlan) workAt(key modelCostSeatKey, taskID string) taskWork {
	work := taskWork{
		IntervalResult: p.intervals.forTask(p.index, key, taskID), claim: workClaim{seat: key, taskID: taskID},
	}
	work.bad = p.claimed[work.claim] || p.index.isBad(modelCostTaskKey{root: key.root, id: taskID}, key)
	if open, ok := p.open[key][taskID]; ok {
		work.open = &open
	}
	return work
}

// measureWork charges the closed work intervals of a task when the seat was
// exclusive in all of them.
func (p *taskActivityPlan) measureWork(row *taskActivityRow, work taskWork) {
	p.claimed[work.claim] = true
	row.spans, row.recorded = work.Spans, true
	switch {
	case len(work.Spans) == 0 && work.StartUnknown:
		row.reason = modelCostReasonStartUnknown
	case len(work.Spans) == 0 || !work.Valid || work.bad || slices.Contains(work.Exclusive, false):
		row.reason = taskcost.ReasonNotExclusive
	}
	if len(work.Spans) > 0 {
		row.start = work.Spans[0].Start
		if row.reason == "" && slices.ContainsFunc(work.Spans, func(span taskcost.Span) bool { return p.shared(row, span) }) {
			row.reason = taskcost.ReasonNotExclusive
		}
	}
}

func (p *taskActivityPlan) measureTask(row *taskActivityRow) {
	task := row.task
	row.seat = usage.RosterKey{Session: task.key.session, Handle: task.Seat}
	row.model = publicTaskModel(ModelAttribution{Model: task.Model, Status: task.ModelStatus}.usableModel())
	worker, found := p.index.seatInTask(modelCostTaskKey{root: task.seatRoot, id: task.Task}, task.Seat)
	if !found {
		row.reason = taskcost.ReasonNotExclusive
		return
	}
	row.seat = worker.seat
	p.measureWork(row, p.workAt(worker, task.Task))
}

// takeTask joins a card only to one settled model task whose root, session,
// and ID all match the current seat. Unknown or conflicting roots fail closed.
func (p *taskActivityPlan) takeTask(card *Card, seat usage.RosterKey) *ModelTask {
	root := p.sessionRoots[seat.Session]
	tasks := slices.DeleteFunc(slices.Clone(p.tasks[cardTaskID(card)]), func(task *ModelTask) bool {
		return root == "" || task.key.session != seat.Session || taskActivityRoot(task.key.root) != root
	})
	if len(tasks) != 1 || !modelTaskSettled(*tasks[0]) || tasks[0].SettledAt == nil || p.consumed[tasks[0].key] {
		return nil
	}
	p.consumed[tasks[0].key] = true
	return tasks[0]
}

func (p *taskActivityPlan) planActive(s Snapshot, row *taskActivityRow) {
	card, working := row.card, isWorkingStage(row.stage)
	row.start = recordedStart(card)
	if row.start.IsZero() && working {
		row.start = card.StageSince
	}
	row.seat, row.reason = p.cardSeat(card)
	p.takeTask(card, row.seat)
	if row.reason != "" {
		return
	}
	row.model = p.liveModel(s, row.seat)
	work := p.workOf(row.seat, cardTaskID(card))
	switch {
	case work.bad || work.outside:
		row.reason = taskcost.ReasonNotExclusive
	case work.open != nil:
		row.start = work.open.Span.Start
		if p.claimed[work.claim] = true; len(work.Spans) > 0 {
			p.measureWork(row, work)
		}
		row.spans = append(slices.Clone(work.Spans), work.open.Span)
		if row.reason == "" && (!work.open.Exclusive || p.shared(row, work.open.Span)) {
			row.reason = taskcost.ReasonNotExclusive
		}
	case working && !row.start.IsZero():
		p.claimed[work.claim] = true
		p.measureTracker(row, p.observed)
	case work.found():
		p.measureWork(row, work)
	case row.start.IsZero():
		row.reason = modelCostReasonStartUnknown
	default:
		// A blocked or waiting task has no recorded work to charge.
		row.reason = taskcost.ReasonNoRows
	}
}

// planFinished admits a card that is done with a recorded close time. A card
// that its source no longer reports, a paused one, and one that was cancelled
// without a recorded time have no completion to report.
func (p *taskActivityPlan) planFinished(s Snapshot, card *Card) (taskActivityRow, bool) {
	row := taskActivityRow{card: card, completed: closeTime(card.Items[0]).UTC(), start: recordedStart(card)}
	if row.completed.IsZero() {
		return row, false
	}
	row.seat, row.reason = p.cardSeat(card)
	if row.task = p.takeTask(card, row.seat); row.task != nil {
		// The work is finished when its review and its card both are.
		if row.task.SettledAt.After(row.completed) {
			row.completed = row.task.SettledAt.UTC()
		}
		row.reason = ""
		p.measureTask(&row)
		return row, p.inWindow(row.completed)
	}
	if !p.inWindow(row.completed) {
		return row, false
	}
	if row.reason != "" {
		return row, true
	}
	row.model = publicTaskModel(s.modelAtWithContext(p.attribution, row.seat, row.completed).usableModel())
	switch work := p.workOf(row.seat, cardTaskID(card)); {
	case work.bad || work.outside:
		row.reason = taskcost.ReasonNotExclusive
	case len(work.Spans) > 0:
		p.measureWork(&row, work)
		if work.open != nil && row.reason == "" {
			// Work was reopened and no record says when it stopped.
			row.reason = modelCostReasonEndUnknown
		}
	default:
		p.claimed[work.claim] = true
		p.measureTracker(&row, row.completed)
	}
	return row, true
}

// measureTracker charges the time between the start and the end that the
// tracker recorded, when nothing else can have used the seat in it.
func (p *taskActivityPlan) measureTracker(row *taskActivityRow, end time.Time) {
	span := taskcost.Span{Start: row.start, End: end}
	switch {
	case row.start.IsZero():
		row.reason = modelCostReasonStartUnknown
	case !row.start.Before(end):
		row.reason = taskcost.ReasonNoRows
	default:
		row.spans = []taskcost.Span{span}
		if p.shared(row, span) {
			row.reason = taskcost.ReasonNotExclusive
		}
	}
}

// shared reports whether another card or another AMQ task can have used the
// seat of row during span.
func (p *taskActivityPlan) shared(row *taskActivityRow, span taskcost.Span) bool {
	root := p.sessionRoots[row.seat.Session]
	if row.task != nil {
		root = taskActivityRoot(row.task.key.root)
	}
	if root == "" {
		return true
	}
	for _, other := range p.occupied[row.seat] {
		if other.root == root && (row.card == nil || other.cardID != row.card.ID) && taskcost.SpansOverlap(span, other.span) {
			return true
		}
	}
	own := ""
	if row.card != nil {
		own = cardTaskID(row.card)
	} else if row.task != nil {
		own = row.task.Task
	}
	for _, key := range p.eventKeys[row.seat] {
		if taskActivityRoot(key.root) != root {
			continue
		}
		for taskID, open := range p.open[key] {
			if taskID != own && taskcost.SpansOverlap(span, open.Span) {
				return true
			}
		}
		for taskID, closed := range p.intervals.forSeat(p.index, key) {
			if taskID != own && slices.ContainsFunc(closed.Spans, func(other taskcost.Span) bool { return taskcost.SpansOverlap(span, other) }) {
				return true
			}
		}
	}
	return false
}

// liveModel names the model that an active seat runs now: the accepted
// attribution, else the last model it reported, else its roster value. Only
// an active task may use the last two.
func (p *taskActivityPlan) liveModel(s Snapshot, seat usage.RosterKey) string {
	if model := s.modelAtWithContext(p.attribution, seat, p.observed).usableModel(); model != "" {
		return publicTaskModel(model)
	}
	var model string
	var latest time.Time
	for _, seen := range s.ModelObservations {
		if seen.Session == seat.Session && seen.Handle == seat.Handle && seen.At.After(latest) && !seen.At.After(p.observed) {
			model, latest = seen.Model, seen.At
		}
	}
	for _, result := range s.Input.Results {
		for _, entry := range result.Result.Roster {
			if model == "" && entry.Session == seat.Session && entry.Handle == seat.Handle {
				model = entry.Model
			}
		}
	}
	return publicTaskModel(NormalizeModelID(model))
}

func publicTaskModel(model string) string {
	if !SafePublicModel(model) {
		return ""
	}
	return model
}

func cardBeadID(card Card) string {
	for _, ref := range card.Refs {
		if ref.Kind == RefBead && SafePublicID(ref.ID) {
			return ref.ID
		}
	}
	return ""
}

// cardTaskID is the ID that AMQ task records use for a card.
func cardTaskID(card *Card) string {
	if bead := cardBeadID(*card); bead != "" {
		return bead
	}
	return card.ID
}

func recordedStart(card *Card) time.Time {
	var earliest time.Time
	for _, item := range card.Items {
		if at := evidenceAt(item, "started_at"); !at.IsZero() && (earliest.IsZero() || at.Before(earliest)) {
			earliest = at
		}
	}
	return earliest.UTC()
}

func publicTaskOwners(row taskActivityRow) []TaskOwner {
	out := []TaskOwner{}
	add := func(owner TaskOwner) {
		if !slices.Contains(out, owner) {
			out = append(out, owner)
		}
	}
	addAgent := func(session, handle string) {
		if !SafePublicSeat("", handle) {
			return
		}
		if !SafePublicID(session) {
			session = ""
		}
		add(TaskOwner{Session: session, Handle: handle, Kind: "agent"})
	}
	if row.card != nil {
		for _, owner := range row.card.Owners {
			switch owner.Kind {
			case OwnerAgent:
				addAgent(owner.Session, owner.Handle)
			case OwnerHuman:
				add(TaskOwner{Handle: "you", Kind: "human"})
			}
		}
	}
	if len(out) == 0 && row.task != nil {
		addAgent(row.task.key.session, row.task.Seat)
	}
	return out
}

func activeCardStage(card Card, colID Column) string {
	if card.Stage != "" {
		return string(card.Stage)
	}
	switch colID {
	case ColumnInFlight:
		return string(StageInProgress)
	case ColumnBlocked:
		return string(StageBlocked)
	default:
		return string(FlagNeedsYou)
	}
}

func isWorkingStage(stage string) bool {
	return stage == string(StageInProgress) || stage == string(StageInReview)
}

// identity returns the public names of a row. A row without a card shows its
// public ID as the title, so a refused ID stays hidden in both fields.
func (row taskActivityRow) identity() (cardID, beadID, title string) {
	if row.card == nil {
		cardID = publicTaskID(row.task.Task)
		return cardID, "", cardID
	}
	cardID, beadID, title = publicTaskID(row.card.ID), cardBeadID(*row.card), cleanTitle(clean(row.card.Title))
	if title == "" {
		title = cardID
	}
	return cardID, beadID, title
}

func (row taskActivityRow) outcome() string {
	switch {
	case row.task != nil:
		return *row.task.FinalVerdict
	case row.card.Cancelled:
		return "cancelled"
	default:
		return "closed"
	}
}

// TaskActivityProjection retains one activity plan for its bounded history
// read and final report. The plan and its event index are read-only after
// preparation; only task costs are updated when history is attached.
type TaskActivityProjection struct {
	state Snapshot
	plan  *taskActivityPlan
	now   time.Time
	opts  TaskActivityOptions
}

// PrepareTaskActivity builds the board projection and the exact task cohort
// that a following history read and Project call use.
func PrepareTaskActivity(s Snapshot, cfg Config, fresh Freshness, now time.Time, opts TaskActivityOptions) (*TaskActivityProjection, error) {
	return prepareTaskActivity(s, cfg, fresh, now, opts, true)
}

func prepareTaskActivity(s Snapshot, cfg Config, fresh Freshness, now time.Time, opts TaskActivityOptions, checkEvidence bool) (*TaskActivityProjection, error) {
	opts, err := normalizeTaskActivityOptions(opts)
	if err != nil {
		return nil, err
	}
	observed := s.SourceObservedAt(fresh)
	if observed.IsZero() {
		return nil, errors.New("no published snapshot")
	}
	if checkEvidence {
		if err := s.EvidenceError(); err != nil {
			return nil, err
		}
	}
	s = s.publicPictureView()
	plan, err := s.planTaskActivity(cfg, fresh, now, observed, opts)
	if err != nil {
		return nil, err
	}
	return &TaskActivityProjection{state: s, plan: plan, now: now, opts: opts}, nil
}

// HistoryFilter returns the bounded response rows needed by Project. The cost
// of a settled task also reads the usage of its lead.
func (p *TaskActivityProjection) HistoryFilter() usage.HistoryResponseFilter {
	plan := p.plan
	filter := modelCostHistoryFilter(plan.mapping, plan.index, plan.history.Tasks, plan.history.Report.Window, plan.intervals)
	for _, row := range slices.Concat(plan.active, plan.finished) {
		for ref, seat := range plan.mapping {
			if seat != row.seat || ref.Harness == "" || ref.ID == "" {
				continue
			}
			for _, span := range row.spans {
				filter.Windows[ref] = append(filter.Windows[ref], usage.HistoryWindow{Since: span.Start, Until: span.End})
			}
		}
	}
	mergeHistoryWindows(filter.Windows)
	return filter
}

// TaskActivityHistoryFilter returns the bounded response-row filter needed to
// attribute tokens and USD for ProjectTaskActivity without reading unrelated
// conversations or unbounded transcript history.
func TaskActivityHistoryFilter(s Snapshot, cfg Config, fresh Freshness, now time.Time, opts TaskActivityOptions) (usage.HistoryResponseFilter, error) {
	filter := usage.HistoryResponseFilter{Windows: map[usage.SessionRef][]usage.HistoryWindow{}}
	if s.SourceObservedAt(fresh).IsZero() {
		return filter, nil
	}
	projection, err := prepareTaskActivity(s, cfg, fresh, now, opts, false)
	if err != nil {
		return filter, err
	}
	return projection.HistoryFilter(), nil
}

// taskActivityCosts measures planned rows against the attached usage history.
type taskActivityCosts struct {
	plan     *taskActivityPlan
	refs     []usage.SessionRef
	rows     map[usage.SessionRef][]edge.HistoryLine
	attached bool
	partial  bool
}

func (s Snapshot) taskActivityCosts(plan *taskActivityPlan) taskActivityCosts {
	costs := taskActivityCosts{
		plan: plan, refs: mappedSessionRefs(plan.mapping), rows: make(map[usage.SessionRef][]edge.HistoryLine, len(s.modelCostHistory)),
		attached: s.modelCostHistory != nil, partial: s.modelCostHistoryPartial,
	}
	for ref, lines := range s.modelCostHistory {
		sorted := slices.Clone(lines)
		sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].At.Before(sorted[j].At) })
		costs.rows[ref] = sorted
	}
	return costs
}

// of returns the figures of one row. Shared or unmeasured work has none, and
// each unavailable status has a reason.
func (c taskActivityCosts) of(row taskActivityRow) ModelCost {
	cost := ModelCost{Reason: row.reason}
	switch {
	case row.reason != "":
	case row.task != nil && len(SettledModelTasks([]ModelTask{*row.task}, c.plan.history.Report.Window)) == 1:
		cost = row.task.Cost
	case c.attached:
		parts := make([]taskcost.TaskCostResult, 0, len(row.spans))
		for _, span := range row.spans {
			part := modelCostForSeatSpan(row.seat, span, c.plan.mapping, c.refs, c.rows)
			if row.completed.IsZero() {
				part = taskcost.MarkInFlight(part)
			}
			parts = append(parts, part)
		}
		combined := combineModelCostIntervals(parts)
		if c.partial {
			combined = modelTaskCostWithPartialHistory(combined)
		}
		cost = modelCostFromResult(combined)
	}
	if cost.Status == "" {
		cost.Status = taskcost.StatusUnavailable
	}
	if cost.TokenStatus == "" {
		cost.TokenStatus = taskcost.TokenStatusUnavailable
	}
	if cost.Reason == "" && (cost.Status == taskcost.StatusUnavailable || cost.TokenStatus == taskcost.TokenStatusUnavailable) {
		switch {
		case c.partial:
			cost.Reason = modelCostReasonHistoryPartial
		case !c.attached:
			cost.Reason = taskActivityReasonUsageUnavailable
		default:
			cost.Reason = taskcost.ReasonNoRows
		}
	}
	return cost
}

// ProjectTaskActivity builds a bounded, privacy-safe report of live active
// tasks and recent finished tasks with attributed tokens, USD, and duration.
// A task is in one list, and each usage row is charged at most once.
func (s Snapshot) ProjectTaskActivity(cfg Config, fresh Freshness, now time.Time, opts TaskActivityOptions) (TaskActivityReport, error) {
	projection, err := PrepareTaskActivity(s, cfg, fresh, now, opts)
	if err != nil {
		return TaskActivityReport{}, err
	}
	return projection.Project(s.modelCostHistory, s.modelCostHistoryPartial)
}

// Project attaches the history selected by HistoryFilter and renders the
// prepared cohort without projecting the board or indexing its messages again.
func (p *TaskActivityProjection) Project(rows map[usage.SessionRef][]edge.HistoryLine, partial bool) (TaskActivityReport, error) {
	s := p.state.WithModelCostHistory(rows, partial)
	if err := s.EvidenceError(); err != nil {
		return TaskActivityReport{}, err
	}
	p.plan.history.attachModelTaskCostsWithIndex(s, p.plan.mapping, p.plan.index, p.plan.intervals)
	return p.project(s), nil
}

func (p *TaskActivityProjection) project(s Snapshot) TaskActivityReport {
	plan, opts, now := p.plan, p.opts, p.now
	observed := plan.observed
	report := TaskActivityReport{
		Schema:             TasksSchema,
		GeneratedAt:        now.UTC(),
		PublishedAt:        s.PublishedAt.UTC(),
		SnapshotAgeSeconds: max(0, now.Sub(observed).Seconds()),
		Stale:              plan.model.Stale,
		Window:             TaskActivityWindow{Duration: opts.Since.String(), Since: plan.since, Until: plan.observed},
		Coverage: TaskActivityCoverage{
			HistoryComplete: plan.history.Report.Window.Covered,
			UsageComplete:   s.modelCostHistory != nil && !s.modelCostHistoryPartial,
			BeadsPresent:    beadsSourcePresent(plan.model),
			ActiveTotal:     len(plan.active),
			HistoryTotal:    len(plan.finished),
		},
		Active:  []ActiveTaskActivity{},
		History: []HistoryTaskActivity{},
	}
	if SafePublicProject(s.ProjectID) {
		report.Project = s.ProjectID
	}

	costs := s.taskActivityCosts(plan)
	for _, row := range plan.active {
		cost := costs.of(row)
		item := ActiveTaskActivity{
			Stage: row.stage, Owners: publicTaskOwners(row), Model: row.model, Exclusive: row.reason == "", InFlight: true,
			Tokens: cost.Tokens, USD: cost.USD, CostKind: cost.CostKind, TokenStatus: cost.TokenStatus, CostStatus: cost.Status, Reason: cost.Reason,
		}
		item.CardID, item.BeadID, item.Title = row.identity()
		item.StartedAt, item.ElapsedSeconds = taskDuration(row.start, plan.observed)
		report.Active = append(report.Active, item)
	}
	for _, row := range plan.finished {
		cost := costs.of(row)
		item := HistoryTaskActivity{
			Outcome: row.outcome(), Owners: publicTaskOwners(row), Model: row.model, CompletedAt: row.completed, Exclusive: row.reason == "",
			Tokens: cost.Tokens, USD: cost.USD, CostKind: cost.CostKind, TokenStatus: cost.TokenStatus, CostStatus: cost.Status, Reason: cost.Reason,
		}
		item.CardID, item.BeadID, item.Title = row.identity()
		item.StartedAt, item.WallSeconds = taskDuration(row.start, row.completed)
		if row.recorded && len(row.spans) > 0 {
			var worked float64
			for _, span := range row.spans {
				worked += span.End.Sub(span.Start).Seconds()
			}
			item.ActiveSeconds = &worked
		}
		report.History = append(report.History, item)
	}

	// Working stages first, then newest start, then card ID.
	sort.SliceStable(report.Active, func(i, j int) bool {
		a, b := report.Active[i], report.Active[j]
		if wa, wb := isWorkingStage(a.Stage), isWorkingStage(b.Stage); wa != wb {
			return wa
		}
		switch {
		case a.StartedAt != nil && b.StartedAt != nil && !a.StartedAt.Equal(*b.StartedAt):
			return a.StartedAt.After(*b.StartedAt)
		case (a.StartedAt == nil) != (b.StartedAt == nil):
			return a.StartedAt != nil
		default:
			return a.CardID < b.CardID
		}
	})
	if len(report.Active) > MaxActiveTasks {
		report.Active = report.Active[:MaxActiveTasks]
		report.Coverage.ActiveTruncated = true
	}
	// Newest completion first, then card ID.
	sort.SliceStable(report.History, func(i, j int) bool {
		a, b := report.History[i], report.History[j]
		if !a.CompletedAt.Equal(b.CompletedAt) {
			return a.CompletedAt.After(b.CompletedAt)
		}
		return a.CardID < b.CardID
	})
	if len(report.History) > opts.Limit {
		report.History = report.History[:opts.Limit]
		report.Coverage.HistoryTruncated = true
	}
	return report
}

// taskDuration returns a known start and the seconds from it to end.
func taskDuration(start, end time.Time) (*time.Time, *float64) {
	if start.IsZero() {
		return nil, nil
	}
	start = start.UTC()
	if end.Before(start) {
		return &start, nil
	}
	seconds := end.Sub(start).Seconds()
	return &start, &seconds
}

func beadsSourcePresent(model Model) bool {
	for _, src := range model.Sources {
		if src.Name == "beads" && !src.HomeAbsent && !src.ReadFailed && src.Status == StatusOK {
			return true
		}
	}
	return false
}
