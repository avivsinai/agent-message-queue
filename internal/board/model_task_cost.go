package board

import (
	"errors"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/usage/edge"
	"github.com/avivsinai/agent-message-queue/usage/taskcost"
)

const (
	modelCostReasonPartialCoverage       = "partial_coverage"
	modelCostReasonHistoryPartial        = "usage_history_incomplete"
	modelCostReasonNotRead               = "not_read_yet"
	modelCostReasonStartUnknown          = "start_unknown"
	modelCostReasonEndUnknown            = "end_unknown"
	modelCostReasonTakeoverUnmeasured    = "takeover_unmeasured"
	modelCostReasonLeadHistoryUnmeasured = "lead_history_unavailable"
)

// WithModelCostHistory attaches exact, deduplicated response rows to an
// in-memory snapshot. The map is read-only after attachment. Native session
// IDs never enter a published snapshot, model report, or rendered face.
// partial marks an incomplete or unavailable history read, not a zero cost.
func (s Snapshot) WithModelCostHistory(rows map[usage.SessionRef][]edge.HistoryLine, partial bool) Snapshot {
	s.modelCostHistory = rows
	s.modelCostHistoryPartial = partial
	return s
}

// ModelCostReading describes a stored usage answer: when the transcripts were
// read for it, and which times of which conversations it holds. Its rows can
// miss a conversation that became a part of a settled task after that. A
// project without a stored answer has a reading with only Now.
type ModelCostReading struct {
	// ReadAt is the start of the transcript reading, zero before the first.
	// Now is the clock of the report, which gives the age.
	ReadAt, Now time.Time
	// Incomplete reports a reading that ended before all transcripts.
	Incomplete bool
	// Covered has one entry for each conversation of the answer. Its windows
	// are sorted, do not touch and end at ReadAt.
	Covered map[usage.SessionRef][]usage.HistoryWindow
}

// WithModelCostReading attaches the rows of a stored answer. A task cost is
// then partial only when the task needs usage that the answer does not hold.
func (s Snapshot) WithModelCostReading(rows map[usage.SessionRef][]edge.HistoryLine, reading ModelCostReading) Snapshot {
	if rows == nil {
		rows = map[usage.SessionRef][]edge.HistoryLine{}
	}
	s = s.WithModelCostHistory(rows, reading.Incomplete)
	s.modelCostReading = &reading
	return s
}

// ModelCostConversations lists the conversations that a stored usage answer
// can name for this board.
func ModelCostConversations(s Snapshot) []usage.SessionRef {
	return mappedSessionRefs(UsageMapping(s.nativeConversations()))
}

// covers reports whether the answer holds every response of ref in window. A
// window without an end stops at the reading.
func (r *ModelCostReading) covers(ref usage.SessionRef, window usage.HistoryWindow) bool {
	until := window.Until
	if until.IsZero() {
		until = r.ReadAt
	}
	return slices.ContainsFunc(r.Covered[ref], func(held usage.HistoryWindow) bool {
		return (held.Since.IsZero() || !window.Since.IsZero() && !window.Since.Before(held.Since)) && !until.After(held.Until)
	})
}

// note states the age of the reading and what it does not hold.
func (r *ModelCostReading) note(unread int) string {
	if r.ReadAt.IsZero() {
		return "The usage of this project is not read yet. The next usage pass of amq-board sync --watch fills it."
	}
	text := "The usage history is " + age(max(r.Now.Sub(r.ReadAt), 0)) + " old"
	switch {
	case unread == 1:
		text += "; usage of 1 conversation is not read yet"
	case unread > 1:
		text += "; usage of " + strconv.Itoa(unread) + " conversations is not read yet"
	}
	if r.Incomplete {
		text += "; its last read was not complete"
	}
	return text + "."
}

type modelCostTaskKey struct {
	root, id string
}

type modelCostMessageKey struct {
	root, id string
}

type modelCostSeatKey struct {
	root string
	seat usage.RosterKey
}

type modelCostEventKind uint8

const (
	modelCostRecordIgnored modelCostEventKind = iota
	modelCostRecordParticipant
	modelCostRecordOpens
	modelCostRecordDelivers
	modelCostRecordCloses
)

type modelCostEventIndex struct {
	events       map[modelCostSeatKey][]taskcost.TaskEvent
	participants map[modelCostTaskKey]map[modelCostSeatKey]bool
	leads        map[modelCostTaskKey]map[modelCostSeatKey]bool
	bad          map[modelCostTaskKey]map[modelCostSeatKey]bool
	roots        map[string]string
}

func (index *modelCostEventIndex) markBad(task modelCostTaskKey, seats ...modelCostSeatKey) {
	if index.bad[task] == nil {
		index.bad[task] = map[modelCostSeatKey]bool{}
	}
	for _, seat := range seats {
		index.bad[task][seat] = true
	}
}

func (index modelCostEventIndex) isBad(task modelCostTaskKey, seat modelCostSeatKey) bool {
	task.root = index.root(task.root)
	seat.root = task.root
	return index.bad[task][seat]
}

// internRoot gives repeated root paths one string backing array. The event
// index uses these paths in composite map keys many times per message.
func (index *modelCostEventIndex) internRoot(root string) string {
	if canonical, ok := index.roots[root]; ok {
		return canonical
	}
	index.roots[root] = root
	return root
}

func (index modelCostEventIndex) root(root string) string {
	if canonical, ok := index.roots[root]; ok {
		return canonical
	}
	return root
}

func modelCostMessageRoot(message Message) string {
	if message.Root != "" {
		return message.Root
	}
	return message.Namespace
}

func modelCostMessageScopes(message Message) []modelEventScope {
	scopes := modelMessageScopes(message)
	if message.Session != "" || len(scopes) < 2 {
		return scopes
	}
	// Model history infers a scope name from a non-empty root. A physical
	// base copy with an empty session is still the canonical base message.
	root := modelCostMessageRoot(message)
	result := scopes[:1]
	for _, scope := range scopes[1:] {
		if scope.root == root && scope.session == "" {
			continue
		}
		result = append(result, scope)
	}
	return result
}

func newModelCostEventIndex(messages map[string]Message) modelCostEventIndex {
	index := modelCostEventIndex{
		events:       make(map[modelCostSeatKey][]taskcost.TaskEvent),
		participants: make(map[modelCostTaskKey]map[modelCostSeatKey]bool),
		bad:          make(map[modelCostTaskKey]map[modelCostSeatKey]bool),
		roots:        make(map[string]string),
	}
	type datedKey struct {
		key     string
		message Message
		at      time.Time
		dated   bool
	}
	// Parse each date once: the sort compares every key many times.
	dated := make([]datedKey, 0, len(messages))
	for key, message := range messages {
		at, err := time.Parse(time.RFC3339Nano, message.Created)
		dated = append(dated, datedKey{key: key, message: message, at: at, dated: err == nil})
	}
	sort.Slice(dated, func(i, j int) bool {
		a, b := dated[i], dated[j]
		if a.dated && b.dated && !a.at.Equal(b.at) {
			return a.at.Before(b.at)
		}
		return a.key < b.key
	})
	openers := map[modelCostMessageKey]modelCostTaskKey{}
	for _, row := range dated {
		message := row.message
		if message.Kind != format.KindTodo || message.ID == "" {
			continue
		}
		event, _, kind, valid := modelCostEvent(message)
		if valid && kind == modelCostRecordOpens {
			for _, scope := range modelCostMessageScopes(message) {
				root := index.internRoot(scope.root)
				openers[modelCostMessageKey{root: root, id: message.ID}] = modelCostTaskKey{root: root, id: event.ID}
			}
		}
	}
	type activeTask struct {
		workers map[modelCostSeatKey]bool
		open    bool
	}
	active := map[modelCostTaskKey]activeTask{}
	seen := map[modelCostMessageKey]bool{}
	taskEvents := map[modelCostTaskKey][]taskcost.TaskEvent{}
	workerEvents := map[modelCostSeatKey][]taskcost.TaskEvent{}
	leadParticipants := map[modelCostTaskKey]map[modelCostSeatKey]bool{}
	reviewers := map[modelCostTaskKey]map[modelCostSeatKey]bool{}
	// Review time belongs to its task, but is outside that task's working
	// intervals. Keep it as other-task work so it cannot leak into the next task.
	reviewOpen := map[modelCostTaskKey]time.Time{}
	reviewEvents := map[modelCostTaskKey][]taskcost.TaskEvent{}
	closeReview := func(taskKey modelCostTaskKey, at time.Time) {
		start, open := reviewOpen[taskKey]
		if !open {
			return
		}
		delete(reviewOpen, taskKey)
		if start.Before(at) {
			id := taskKey.id + "\x00review"
			reviewEvents[taskKey] = append(reviewEvents[taskKey], taskcost.TaskEvent{ID: id, At: start}, taskcost.TaskEvent{ID: id, At: at, Closed: true})
		}
	}
	for _, row := range dated {
		original := row.message
		canonicalKey := modelCostMessageKey{root: index.internRoot(modelCostMessageRoot(original)), id: original.ID}
		if original.ID != "" && seen[canonicalKey] {
			continue
		}
		for i, scope := range modelCostMessageScopes(original) {
			message := original
			root := index.internRoot(scope.root)
			message.Root = root
			message.Session = scope.session
			if i == 0 {
				// A base-root message has an empty session name. The model
				// history scope fallback is not a native seat identity.
				message.Session = original.Session
			}
			if i > 0 {
				// The sender is evidence in its canonical root only. Other
				// physical copies prove recipient participation in that root.
				message.From = ""
			}
			event, sender, kind, valid := modelCostEvent(message)
			if kind == modelCostRecordIgnored {
				event, sender, kind, valid = modelCostDispatchClose(message, openers)
			}
			if kind == modelCostRecordIgnored {
				continue
			}
			taskKey := modelCostTaskKey{root: root, id: event.ID}
			senderSeat := modelCostSeatKey{root: root, seat: sender}
			recipients := modelCostRecipientSeats(message, root)
			seats := append([]modelCostSeatKey{}, recipients...)
			if sender.Handle != "" {
				seats = append(seats, senderSeat)
			}
			if !valid {
				// Unreadable or conflicting work history cannot prove exclusivity.
				// Scope the refusal to its explicit task, or to the assignments
				// it touched when its task identity is not trustworthy.
				if taskKey.id != "" {
					index.markBad(taskKey, seats...)
				} else {
					for activeKey, current := range active {
						if !current.open {
							continue
						}
						for _, seat := range seats {
							if current.workers[seat] || leadParticipants[activeKey][seat] {
								index.markBad(activeKey, seat)
							}
						}
					}
				}
				continue
			}
			if index.participants[taskKey] == nil {
				index.participants[taskKey] = map[modelCostSeatKey]bool{}
			}
			for _, seat := range seats {
				index.participants[taskKey][seat] = true
			}
			if leadParticipants[taskKey] == nil {
				leadParticipants[taskKey] = map[modelCostSeatKey]bool{}
			}
			current := active[taskKey]
			if kind == modelCostRecordDelivers && len(message.To) == 1 && message.To[0] == message.From {
				// Dispatch records a merge to its own actor. After the work closed,
				// or for another seat's work, it is evidence of that actor and not
				// a delivery by it.
				seat, _ := message.Context["seat"].(string)
				if !current.open || seat != "" && seat != message.From {
					kind = modelCostRecordParticipant
				}
			}
			switch kind {
			case modelCostRecordParticipant:
				closeReview(taskKey, event.At)
				if sender.Handle != "" {
					if reviewers[taskKey] == nil {
						reviewers[taskKey] = map[modelCostSeatKey]bool{}
					}
					reviewers[taskKey][senderSeat] = true
				}
			case modelCostRecordOpens:
				name, _ := message.Context["event"].(string)
				if name == "reviewed" {
					closeReview(taskKey, event.At)
					if sender.Handle != "" {
						if reviewers[taskKey] == nil {
							reviewers[taskKey] = map[modelCostSeatKey]bool{}
						}
						reviewers[taskKey][senderSeat] = true
					}
				}
				switch {
				case message.Kind == format.KindTodo, name == "reviewed":
					if len(recipients) > 0 {
						current.workers = modelCostSeatSet(recipients)
					}
				case !current.open || len(current.workers) == 0:
					current.workers = modelCostSeatSet(recipients)
				}
				if len(current.workers) == 0 && sender.Handle != "" {
					current.workers = modelCostSeatSet([]modelCostSeatKey{senderSeat})
				}
				modelCostAppendEvents(workerEvents, current.workers, event)
				if sender.Handle != "" {
					lead := senderSeat
					if pull, ok := message.Context[format.DispatchPullRequester].(string); ok && pull != "" {
						lead = modelCostSeatKey{root: root, seat: usage.RosterKey{Session: message.Session, Handle: pull}}
						index.participants[taskKey][lead] = true
					}
					leadParticipants[taskKey][lead] = true
				}
				current.open = true
			case modelCostRecordDelivers:
				if sender.Handle != "" {
					if current.open && len(current.workers) > 0 && !current.workers[senderSeat] {
						index.markBad(taskKey, senderSeat)
						for seat := range current.workers {
							index.markBad(taskKey, seat)
						}
					}
					workerEvents[senderSeat] = append(workerEvents[senderSeat], event)
					current.workers = modelCostSeatSet([]modelCostSeatKey{senderSeat})
					current.open = false
					if _, open := reviewOpen[taskKey]; !open {
						reviewOpen[taskKey] = event.At
					}
				}
				for _, seat := range recipients {
					leadParticipants[taskKey][seat] = true
				}
			case modelCostRecordCloses:
				workers := modelCostSeatSet(recipients)
				if len(workers) == 0 {
					workers = current.workers
				}
				modelCostAppendEvents(workerEvents, workers, event)
				_, finish := message.Context[format.DispatchFinish]
				if finish || modelCostSeatSetsOverlap(current.workers, workers) {
					current.workers = workers
					current.open = false
				}
				if sender.Handle != "" {
					leadParticipants[taskKey][senderSeat] = true
				}
			}
			active[taskKey] = current
			if kind != modelCostRecordParticipant {
				taskEvents[taskKey] = append(taskEvents[taskKey], event)
			}
		}
		if original.ID != "" {
			seen[canonicalKey] = true
		}
	}
	for taskKey, start := range reviewOpen {
		reviewEvents[taskKey] = append(reviewEvents[taskKey], taskcost.TaskEvent{ID: taskKey.id + "\x00review", At: start})
	}
	// Group each worker's events by task once. Filtering the worker's whole
	// history separately for every task makes large settled projects quadratic.
	workerTaskEvents := make(map[modelCostSeatKey]map[string][]taskcost.TaskEvent, len(workerEvents))
	for seat, events := range workerEvents {
		byTask := make(map[string][]taskcost.TaskEvent)
		for _, event := range events {
			byTask[event.ID] = append(byTask[event.ID], event)
		}
		workerTaskEvents[seat] = byTask
	}
	for taskKey, seats := range index.participants {
		for seat := range seats {
			if leadParticipants[taskKey][seat] {
				index.events[seat] = append(index.events[seat], taskEvents[taskKey]...)
			} else {
				index.events[seat] = append(index.events[seat], workerTaskEvents[seat][taskKey.id]...)
			}
			if reviewers[taskKey][seat] || leadParticipants[taskKey][seat] {
				index.events[seat] = append(index.events[seat], reviewEvents[taskKey]...)
			}
		}
	}
	index.leads = leadParticipants
	return index
}

func modelCostRecipientSeats(message Message, root string) []modelCostSeatKey {
	seen := map[modelCostSeatKey]bool{}
	var seats []modelCostSeatKey
	for _, handle := range message.To {
		seat := modelCostSeatKey{root: root, seat: usage.RosterKey{Session: message.Session, Handle: handle}}
		if handle == "" || seen[seat] {
			continue
		}
		seen[seat] = true
		seats = append(seats, seat)
	}
	return seats
}

func modelCostSeatSet(seats []modelCostSeatKey) map[modelCostSeatKey]bool {
	set := make(map[modelCostSeatKey]bool, len(seats))
	for _, seat := range seats {
		set[seat] = true
	}
	return set
}

func modelCostSeatSetsOverlap(a, b map[modelCostSeatKey]bool) bool {
	for seat := range a {
		if b[seat] {
			return true
		}
	}
	return false
}

func modelCostAppendEvents(events map[modelCostSeatKey][]taskcost.TaskEvent, seats map[modelCostSeatKey]bool, event taskcost.TaskEvent) {
	for seat := range seats {
		events[seat] = append(events[seat], event)
	}
}

func modelCostDispatchClose(message Message, openers map[modelCostMessageKey]modelCostTaskKey) (taskcost.TaskEvent, usage.RosterKey, modelCostEventKind, bool) {
	seat := usage.RosterKey{Session: message.Session, Handle: message.From}
	if message.Kind != format.KindDecision {
		return taskcost.TaskEvent{}, seat, modelCostRecordIgnored, true
	}
	_, finish := message.Context[format.DispatchFinish]
	if !finish && !slices.Contains(message.Labels, thread.SettledThrough) {
		return taskcost.TaskEvent{}, seat, modelCostRecordIgnored, true
	}
	root := modelCostMessageRoot(message)
	taskKey, found := modelCostTaskKey{}, false
	for _, ref := range message.Refs {
		candidate, ok := openers[modelCostMessageKey{root: root, id: ref}]
		if !ok {
			continue
		}
		if found && candidate != taskKey {
			return taskcost.TaskEvent{}, seat, modelCostRecordCloses, false
		}
		taskKey, found = candidate, true
	}
	if !found {
		return taskcost.TaskEvent{}, seat, modelCostRecordIgnored, true
	}
	at, err := time.Parse(time.RFC3339Nano, message.Created)
	if err != nil {
		return taskcost.TaskEvent{}, seat, modelCostRecordCloses, false
	}
	return taskcost.TaskEvent{ID: taskKey.id, At: at.UTC(), Closed: true}, seat, modelCostRecordCloses, true
}

// modelCostEvent admits only records that can prove participation or a work
// boundary. Dispatch todos and direct assignments open the first interval;
// a reviewed fix verdict opens rework; explicit delivered events close it.
// Pass/takeover reviews prove participation but do not reopen work. Audits,
// owner dispositions, and arbitrary task-labelled records have no cost effect.
func modelCostEvent(m Message) (taskcost.TaskEvent, usage.RosterKey, modelCostEventKind, bool) {
	seat := usage.RosterKey{Session: m.Session, Handle: m.From}
	name := ""
	if value, present := m.Context["event"]; present && value != nil {
		var ok bool
		name, ok = value.(string)
		if !ok {
			return taskcost.TaskEvent{}, seat, modelCostRecordOpens, false
		}
	}
	kind := modelCostRecordIgnored
	switch name {
	case "assigned":
		kind = modelCostRecordOpens
	case "delivered":
		kind = modelCostRecordDelivers
	case "reviewed":
		kind = modelCostRecordParticipant
		verdict, ok := m.Context["verdict"].(string)
		if !ok {
			return taskcost.TaskEvent{}, seat, kind, false
		}
		switch verdict {
		case "fix":
			kind = modelCostRecordOpens
		case "pass", "takeover":
		default:
			return taskcost.TaskEvent{}, seat, kind, false
		}
	case "audited", "review_disposition":
		return taskcost.TaskEvent{}, seat, modelCostRecordIgnored, true
	case "":
		if m.Kind == "todo" {
			if _, present := m.Context["task_ref"]; present {
				kind = modelCostRecordOpens
			}
		}
	default:
		return taskcost.TaskEvent{}, seat, modelCostRecordIgnored, true
	}
	if kind == modelCostRecordIgnored {
		return taskcost.TaskEvent{}, seat, kind, true
	}
	contextTask, hasTask, valid := modelCostStringField(m.Context, "task")
	if !valid {
		return taskcost.TaskEvent{}, seat, kind, false
	}
	taskRef, hasRef, valid := modelCostStringField(m.Context, "task_ref")
	if !valid || hasTask && hasRef && contextTask != taskRef {
		return taskcost.TaskEvent{}, seat, kind, false
	}
	if !hasTask {
		contextTask = taskRef
	}
	if kind == modelCostRecordDelivers && !hasTask && !hasRef {
		// A task label can select model-quality history, but it is not an
		// explicit delivery binding and cannot close a cost interval.
		return taskcost.TaskEvent{}, seat, modelCostRecordIgnored, true
	}
	if !hasTask && !hasRef && firstTaskLabel(m.Labels) == "" {
		return taskcost.TaskEvent{}, seat, modelCostRecordIgnored, true
	}
	id, err := modelEventTaskID(contextTask, m.Labels)
	if err != nil {
		return taskcost.TaskEvent{}, seat, kind, false
	}
	at, err := time.Parse(time.RFC3339Nano, m.Created)
	if err != nil {
		return taskcost.TaskEvent{}, seat, kind, false
	}
	return taskcost.TaskEvent{ID: id, At: at.UTC(), Delivered: kind == modelCostRecordDelivers}, seat, kind, true
}

func modelCostStringField(context map[string]any, name string) (string, bool, bool) {
	raw, present := context[name]
	if !present || raw == nil {
		return "", false, true
	}
	value, ok := raw.(string)
	return value, true, ok
}

func (index modelCostEventIndex) seatInTask(taskKey modelCostTaskKey, handle string) (modelCostSeatKey, bool) {
	taskKey.root = index.root(taskKey.root)
	var found modelCostSeatKey
	seen := false
	for seat := range index.participants[taskKey] {
		if seat.seat.Handle != handle {
			continue
		}
		if seen && seat != found {
			return modelCostSeatKey{}, false
		}
		found, seen = seat, true
	}
	return found, seen
}

func (index modelCostEventIndex) leadInTask(taskKey modelCostTaskKey, handle string) (modelCostSeatKey, bool) {
	taskKey.root = index.root(taskKey.root)
	if seat, found := index.seatInTask(taskKey, handle); found && index.leads[taskKey][seat] {
		return seat, true
	}
	// A reviewer who was not assigned or given a delivery is not the task's
	// lead. A single dispatch/delivery lead remains unambiguous.
	if len(index.leads[taskKey]) == 1 {
		for seat := range index.leads[taskKey] {
			return seat, true
		}
	}
	return modelCostSeatKey{}, false
}

type modelCostIntervalCache map[modelCostSeatKey]map[string]taskcost.IntervalResult

func (cache modelCostIntervalCache) forTask(index modelCostEventIndex, seat modelCostSeatKey, taskID string) taskcost.IntervalResult {
	if result, found := cache.forSeat(index, seat)[taskID]; found {
		return result
	}
	return taskcost.IntervalResult{Valid: true, StartUnknown: true}
}

func (cache modelCostIntervalCache) forSeat(index modelCostEventIndex, seat modelCostSeatKey) map[string]taskcost.IntervalResult {
	seat.root = index.root(seat.root)
	byTask, cached := cache[seat]
	if !cached {
		byTask = taskcost.ExclusiveIntervalsByTask(index.events[seat])
		cache[seat] = byTask
	}
	return byTask
}

// ErrModelCostEvidence reports a snapshot that keeps no message rows, such as
// the compact one of a watch. Its settled tasks are not known, which is not the
// same as no settled task.
var ErrModelCostEvidence = errors.New("the settled tasks need the messages of the published board")

// ModelCostHistoryFilter bounds native responses to every retained settled
// task, independent of the later report window. Exact task intervals are used
// where known; incomplete interval evidence conservatively retains that seat's
// conversation so the existing unknown/partial reason remains truthful.
func ModelCostHistoryFilter(s Snapshot) (usage.HistoryResponseFilter, error) {
	empty := usage.HistoryResponseFilter{Windows: map[usage.SessionRef][]usage.HistoryWindow{}}
	if s.watch != nil {
		return empty, ErrModelCostEvidence
	}
	var first, last time.Time
	for _, message := range s.Messages {
		at, err := time.Parse(time.RFC3339Nano, message.Created)
		if err != nil {
			continue
		}
		if first.IsZero() || at.Before(first) {
			first = at
		}
		if last.IsZero() || at.After(last) {
			last = at
		}
	}
	if first.IsZero() {
		return empty, nil
	}
	history, err := s.modelHistoryEvents(first, last.Add(time.Nanosecond))
	if err != nil {
		return empty, err
	}
	history.Tasks, history.Findings, history.reviewCycles = s.projectModelEvents(history.events, history.Report.Window, history.Report.Window.Covered)
	mapping := UsageMapping(s.nativeConversations())
	index := newModelCostEventIndex(s.Messages)
	return modelCostHistoryFilter(mapping, index, history.Tasks, history.Report.Window, modelCostIntervalCache{}), nil
}

// modelCostWindows are the times in which the responses of a seat count for
// one task. One unbounded window stands for a task whose times are not known.
func modelCostWindows(result taskcost.IntervalResult) []usage.HistoryWindow {
	if !result.Valid || result.StartUnknown || result.EndUnknown {
		return []usage.HistoryWindow{{}}
	}
	windows := []usage.HistoryWindow{}
	for i, span := range result.Spans {
		if i < len(result.Exclusive) && result.Exclusive[i] {
			windows = append(windows, usage.HistoryWindow{Since: span.Start, Until: span.End})
		}
	}
	return windows
}

func modelCostHistoryFilter(mapping usage.Mapping, index modelCostEventIndex, tasks []ModelTask, window ModelsWindow, intervals modelCostIntervalCache) usage.HistoryResponseFilter {
	filter := usage.HistoryResponseFilter{Windows: map[usage.SessionRef][]usage.HistoryWindow{}}
	refs := map[usage.RosterKey][]usage.SessionRef{}
	for ref, seat := range mapping {
		if ref.Harness != "" && ref.ID != "" && seat.Handle != "" {
			refs[seat] = append(refs[seat], ref)
		}
	}
	add := func(seat modelCostSeatKey, taskID string) {
		windows := modelCostWindows(intervals.forTask(index, seat, taskID))
		for _, ref := range refs[seat.seat] {
			if _, found := filter.Windows[ref]; !found {
				filter.Windows[ref] = []usage.HistoryWindow{}
			}
			filter.Windows[ref] = append(filter.Windows[ref], windows...)
		}
	}
	for _, task := range SettledModelTasks(tasks, window) {
		taskKey := modelCostTaskKey{root: task.seatRoot, id: task.Task}
		if worker, found := index.seatInTask(taskKey, task.Seat); found {
			add(worker, task.Task)
		}
		if task.Lead != nil {
			leadTaskKey := modelCostTaskKey{root: task.leadRoot, id: task.Task}
			if lead, found := index.leadInTask(leadTaskKey, *task.Lead); found {
				add(lead, task.Task)
			}
		}
	}
	mergeHistoryWindows(filter.Windows)
	return filter
}

// mergeHistoryWindows sorts and joins the windows of each conversation. One
// unbounded window replaces all others.
func mergeHistoryWindows(windowsByRef map[usage.SessionRef][]usage.HistoryWindow) {
	for ref, windows := range windowsByRef {
		sort.Slice(windows, func(i, j int) bool {
			if !windows[i].Since.Equal(windows[j].Since) {
				return windows[i].Since.Before(windows[j].Since)
			}
			return windows[i].Until.Before(windows[j].Until)
		})
		merged := windows[:0]
		for _, next := range windows {
			if next.Since.IsZero() && next.Until.IsZero() {
				merged = []usage.HistoryWindow{{}}
				break
			}
			if len(merged) == 0 {
				merged = append(merged, next)
				continue
			}
			last := &merged[len(merged)-1]
			if last.Until.IsZero() || !next.Since.After(last.Until) {
				if last.Until.IsZero() || next.Until.IsZero() || next.Until.After(last.Until) {
					last.Until = next.Until
				}
				continue
			}
			merged = append(merged, next)
		}
		windowsByRef[ref] = merged
	}
}

// mappedSessionRefs lists the conversations that name one seat, in a stable
// order.
func mappedSessionRefs(mapping map[usage.SessionRef]usage.RosterKey) []usage.SessionRef {
	refs := make([]usage.SessionRef, 0, len(mapping))
	for ref, seat := range mapping {
		if ref.Harness == "" || ref.ID == "" || seat.Handle == "" {
			// An incomplete conversation identity must not bind to another record.
			continue
		}
		refs = append(refs, ref)
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Harness != refs[j].Harness {
			return refs[i].Harness < refs[j].Harness
		}
		return refs[i].ID < refs[j].ID
	})
	return refs
}

func (h *ModelHistory) attachModelTaskCosts(s Snapshot) {
	if s.modelCostHistory == nil && !s.modelCostHistoryPartial {
		return
	}
	h.attachModelTaskCostsWithIndex(s, UsageMapping(s.nativeConversations()), newModelCostEventIndex(s.Messages), modelCostIntervalCache{})
}

// attachModelTaskCostsWithIndex charges history with the event index the
// caller already built for this same snapshot and task cohort.
func (h *ModelHistory) attachModelTaskCostsWithIndex(s Snapshot, mapping usage.Mapping, index modelCostEventIndex, intervalCache modelCostIntervalCache) {
	if s.modelCostHistory == nil && !s.modelCostHistoryPartial {
		return
	}
	refs := mappedSessionRefs(mapping)
	filter := modelCostHistoryFilter(mapping, index, h.Tasks, h.Report.Window, intervalCache)
	costRows := make(map[usage.SessionRef][]edge.HistoryLine, len(filter.Windows))
	for ref := range filter.Windows {
		lines := s.modelCostHistory[ref]
		selected := make([]edge.HistoryLine, 0, len(lines))
		for _, line := range lines {
			for _, window := range filter.Windows[ref] {
				if (window.Since.IsZero() || !line.At.Before(window.Since)) && (window.Until.IsZero() || line.At.Before(window.Until)) {
					selected = append(selected, line)
					break
				}
			}
		}
		if len(selected) > 0 {
			sort.SliceStable(selected, func(i, j int) bool { return selected[i].At.Before(selected[j].At) })
			costRows[ref] = selected
		}
	}
	unread := map[usage.SessionRef]bool{}
	// readInTime reports whether the answer holds the usage that a seat has in
	// a task, and collects the conversations where it does not.
	readInTime := func(seat modelCostSeatKey, intervals taskcost.IntervalResult) bool {
		if s.modelCostReading == nil {
			return true
		}
		held := true
		for _, ref := range refs {
			if mapping[ref] != seat.seat || !usage.HistoryReadsHarness(ref.Harness) {
				continue
			}
			for _, window := range modelCostWindows(intervals) {
				if !s.modelCostReading.covers(ref, window) {
					unread[ref], held = true, false
				}
			}
		}
		return held
	}
	accepted := map[modelCostTaskKey]bool{}
	for _, task := range SettledModelTasks(h.Tasks, h.Report.Window) {
		accepted[modelCostTaskKey{root: task.seatRoot, id: task.Task}] = true
	}
	for i := range h.Tasks {
		task := &h.Tasks[i]
		taskKey := modelCostTaskKey{root: task.seatRoot, id: task.Task}
		if !accepted[taskKey] {
			continue
		}
		workerSeat, workerKnown := index.seatInTask(taskKey, task.Seat)
		if !workerKnown {
			task.Cost = ModelCost{Status: taskcost.StatusUnavailable, Reason: taskcost.ReasonNotExclusive}
			continue
		}
		workerIntervals := intervalCache.forTask(index, workerSeat, task.Task)
		switch {
		case workerIntervals.StartUnknown:
			task.Cost = ModelCost{Status: taskcost.StatusUnavailable, Reason: modelCostReasonStartUnknown}
			continue
		case index.isBad(taskKey, workerSeat):
			task.Cost = ModelCost{Status: taskcost.StatusUnavailable, Reason: taskcost.ReasonNotExclusive}
			continue
		}

		leadSeat, leadKnown := modelCostSeatKey{}, false
		selfLed := false
		leadIntervals := taskcost.IntervalResult{}
		leadInvalid := false
		leadTaskKey := modelCostTaskKey{}
		if task.Lead != nil {
			leadTaskKey = modelCostTaskKey{root: task.leadRoot, id: task.Task}
			leadSeat, leadKnown = index.leadInTask(leadTaskKey, *task.Lead)
			selfLed = leadKnown && leadSeat == workerSeat
			if leadKnown && !selfLed {
				leadIntervals = intervalCache.forTask(index, leadSeat, task.Task)
				leadInvalid = !leadIntervals.Valid
			}
		}
		leadMapped := false
		if leadKnown {
			for _, ref := range refs {
				leadMapped = leadMapped || mapping[ref] == leadSeat.seat && usage.HistoryReadsHarness(ref.Harness)
			}
		}
		parts := make([]taskcost.TaskCostResult, 0, len(workerIntervals.Spans))
		for i, span := range workerIntervals.Spans {
			worker := modelCostForSeatSpan(workerSeat.seat, span, mapping, refs, costRows)
			lead := taskcost.TaskCostResult{Status: taskcost.StatusUnavailable, Reason: taskcost.ReasonNoRows}
			leadExclusive := false
			switch {
			case selfLed:
				lead = taskcost.TaskCostResult{Status: taskcost.StatusOK}
				leadExclusive = true
			case leadKnown && !leadMapped:
				lead = taskcost.TaskCostResult{Status: taskcost.StatusUnavailable, Reason: modelCostReasonLeadHistoryUnmeasured}
			case leadKnown:
				lead = modelCostForSeatSpan(leadSeat.seat, span, mapping, refs, costRows)
			}
			if leadKnown && !selfLed {
				for j, leadSpan := range leadIntervals.Spans {
					if leadSpan == span && !index.isBad(leadTaskKey, leadSeat) && j < len(leadIntervals.Exclusive) {
						leadExclusive = leadIntervals.Exclusive[j]
					}
				}
			}
			parts = append(parts, taskcost.ComposeTaskCost(worker, lead, workerIntervals.Exclusive[i], leadExclusive))
		}
		composed := combineModelCostIntervals(parts)
		read := readInTime(workerSeat, workerIntervals)
		if leadKnown && !selfLed {
			read = readInTime(leadSeat, leadIntervals) && read
		}
		switch {
		case !read:
			composed = modelTaskCostWithPartialHistory(composed, modelCostReasonNotRead)
		case s.modelCostHistoryPartial:
			composed = modelTaskCostWithPartialHistory(composed, modelCostReasonHistoryPartial)
		}
		task.Cost = modelCostFromResult(composed)
		if (!workerIntervals.Valid || leadInvalid) && task.Cost.Status != taskcost.StatusUnavailable {
			task.Cost.Status, task.Cost.Reason = taskcost.StatusPartial, taskcost.ReasonNotExclusive
			task.Cost.TokenStatus = degradeModelTokenStatus(task.Cost.TokenStatus)
		} else if task.Cost.Status != taskcost.StatusUnavailable {
			switch {
			case task.FinalVerdict != nil && *task.FinalVerdict == "takeover":
				task.Cost.Status, task.Cost.Reason = taskcost.StatusPartial, modelCostReasonTakeoverUnmeasured
				task.Cost.TokenStatus = degradeModelTokenStatus(task.Cost.TokenStatus)
			case workerIntervals.EndUnknown:
				task.Cost.Status, task.Cost.Reason = taskcost.StatusPartial, modelCostReasonEndUnknown
				task.Cost.TokenStatus = degradeModelTokenStatus(task.Cost.TokenStatus)
			}
		} else {
			if (!workerIntervals.Valid || leadInvalid) || (task.FinalVerdict != nil && *task.FinalVerdict == "takeover") || workerIntervals.EndUnknown {
				task.Cost.TokenStatus = degradeModelTokenStatus(task.Cost.TokenStatus)
			}
			if workerIntervals.EndUnknown && task.Cost.Reason == taskcost.ReasonNoRows {
				task.Cost.Status, task.Cost.Reason = taskcost.StatusPartial, modelCostReasonEndUnknown
			}
		}
	}
	if s.modelCostReading != nil {
		h.usageNote = s.modelCostReading.note(len(unread))
	}
}

func modelCostFromResult(composed taskcost.TaskCostResult) ModelCost {
	cost := ModelCost{
		Status:       composed.Status,
		USD:          composed.USD,
		Reason:       composed.Reason,
		CostKind:     composed.CostKind,
		PricedRows:   composed.PricedRows,
		AcceptedRows: composed.AcceptedRows,
		Tokens:       composed.Tokens,
		TokenRows:    composed.TokenRows,
	}
	if composed.Tokens != nil && composed.TokenStatus != "" {
		cost.TokenStatus = composed.TokenStatus
	}
	if composed.DurationSeconds > 0 {
		d := composed.DurationSeconds
		cost.ActiveSeconds = &d
	}
	return cost
}

func degradeModelTokenStatus(status string) string {
	if status == taskcost.TokenStatusOK {
		return taskcost.TokenStatusPartial
	}
	return status
}

func combineModelCostIntervals(parts []taskcost.TaskCostResult) taskcost.TaskCostResult {
	result := taskcost.TaskCostResult{Status: taskcost.StatusUnavailable, TokenStatus: taskcost.TokenStatusUnavailable}
	allOK := len(parts) > 0
	allTokensOK := len(parts) > 0
	var total float64
	hasAmount := false
	for _, part := range parts {
		result.AcceptedRows += part.AcceptedRows
		result.PricedRows += part.PricedRows
		result.TokenRows += part.TokenRows
		result.DurationSeconds += part.DurationSeconds
		result.InFlight = result.InFlight || part.InFlight
		result.Reason = mergeModelCostReason(result.Reason, part.Reason)
		result.CostKind = mergeModelCostKind(result.CostKind, part.CostKind)
		allOK = allOK && part.Status == taskcost.StatusOK
		allTokensOK = allTokensOK && part.TokenStatus == taskcost.TokenStatusOK
		if part.Tokens != nil {
			result.Tokens = taskcost.AddTokenUsagePtr(result.Tokens, part.Tokens)
		}
		if part.USD != nil {
			total += *part.USD
			hasAmount = true
		}
	}
	if result.Tokens != nil {
		if allTokensOK && !result.InFlight {
			result.TokenStatus = taskcost.TokenStatusOK
		} else {
			result.TokenStatus = taskcost.TokenStatusPartial
		}
	}
	if hasAmount {
		result.USD = &total
		if allOK && !result.InFlight {
			result.Status, result.Reason = taskcost.StatusOK, ""
		} else {
			result.Status = taskcost.StatusPartial
		}
	} else if result.Reason == "" {
		result.Reason = taskcost.ReasonNoRows
	}
	return result
}

func modelCostForSeatSpan(seat usage.RosterKey, span taskcost.Span, mapping map[usage.SessionRef]usage.RosterKey, refs []usage.SessionRef, rows map[usage.SessionRef][]edge.HistoryLine) taskcost.TaskCostResult {
	result := taskcost.TaskCostResult{Status: taskcost.StatusUnavailable, Reason: taskcost.ReasonNoRows, TokenStatus: taskcost.TokenStatusUnavailable}
	if seat.Handle == "" || span.Start.IsZero() || !span.Start.Before(span.End) {
		return result
	}
	result.DurationSeconds = span.End.Sub(span.Start).Seconds()
	for _, ref := range refs {
		if mapping[ref] != seat {
			continue
		}
		part := taskcost.SortedTaskCost(rows[ref], ref.ID, span.Start, span.End)
		if part.AcceptedRows == 0 {
			continue
		}
		result.AcceptedRows += part.AcceptedRows
		result.PricedRows += part.PricedRows
		result.TokenRows += part.TokenRows
		if part.Tokens != nil {
			result.Tokens = taskcost.AddTokenUsagePtr(result.Tokens, part.Tokens)
		}
		if part.USD != nil {
			if result.USD == nil {
				zero := 0.0
				result.USD = &zero
			}
			*result.USD += *part.USD
		}
		result.Reason = mergeModelCostReason(result.Reason, part.Reason)
		result.CostKind = mergeModelCostKind(result.CostKind, part.CostKind)
	}
	if result.AcceptedRows == 0 {
		result.Status = taskcost.StatusUnavailable
		return result
	}
	result.TokenStatus = taskcost.TokenCoverageStatus(result.TokenRows, result.AcceptedRows)
	if result.PricedRows == 0 {
		result.Status = taskcost.StatusUnavailable
		result.Reason = taskcost.ReasonUnpricedRows
		return result
	}
	if result.PricedRows == result.AcceptedRows {
		result.Status, result.Reason = taskcost.StatusOK, ""
	} else {
		result.Status, result.Reason = taskcost.StatusPartial, taskcost.ReasonUnpricedRows
	}
	return result
}

func modelTaskCostWithPartialHistory(result taskcost.TaskCostResult, reason string) taskcost.TaskCostResult {
	if result.TokenStatus == taskcost.TokenStatusOK {
		result.TokenStatus = taskcost.TokenStatusPartial
	}
	if result.Status == taskcost.StatusUnavailable {
		result.Reason = reason
		return result
	}
	result.Status = taskcost.StatusPartial
	result.Reason = reason
	return result
}

func mergeModelCostKind(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" || a == b {
		return a
	}
	return taskcost.CostKindMixed
}

func mergeModelCostReason(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" || a == b {
		return a
	}
	if a == modelCostReasonNotRead || b == modelCostReasonNotRead {
		// The next usage pass changes the sum, so this reason comes first.
		return modelCostReasonNotRead
	}
	return modelCostReasonPartialCoverage
}

func (group *modelQualityAggregate) addModelTaskCost(task ModelTask) {
	cost := &group.modelCost
	cost.AcceptedTasks++
	cost.AcceptedRows += task.Cost.AcceptedRows
	cost.PricedRows += task.Cost.PricedRows
	cost.Reason = mergeModelCostReason(cost.Reason, task.Cost.Reason)
	cost.CostKind = mergeModelCostKind(cost.CostKind, task.Cost.CostKind)
	cost.Incomplete = cost.Incomplete || task.Cost.Status != taskcost.StatusOK
	if task.Cost.USD == nil {
		return
	}
	cost.CoveredTasks++
	cost.USD += *task.Cost.USD
	cost.HasUSD = true
}

func (group *modelQualityAggregate) finishModelTaskCost() {
	cost := group.modelCost
	result := ModelCost{Status: taskcost.StatusUnavailable, Reason: cost.Reason, CostKind: cost.CostKind,
		AcceptedTasks: cost.AcceptedTasks, AcceptedRows: cost.AcceptedRows,
		PricedRows: cost.PricedRows, CoveredTasks: cost.CoveredTasks}
	if cost.AcceptedTasks > 0 && cost.HasUSD {
		// The settled-task denominator stays fixed. Partial figures are lower
		// bounds, not invented zeros for tasks whose cost is unavailable.
		mean := cost.USD / float64(cost.AcceptedTasks)
		result.USD = &mean
		if !cost.Incomplete && cost.CoveredTasks == cost.AcceptedTasks {
			result.Status, result.Reason = taskcost.StatusOK, ""
		} else {
			result.Status = taskcost.StatusPartial
		}
	}
	group.row.CostPerAccepted = result
}

func modelCostTextReason(reason string) string {
	switch reason {
	case taskcost.ReasonWorkerOnly:
		return "worker only"
	case taskcost.ReasonNotExclusive:
		return "overlapping tasks"
	case taskcost.ReasonNoRows:
		return "no priced usage"
	case modelCostReasonHistoryPartial:
		return "usage history incomplete"
	case modelCostReasonNotRead:
		return "not read yet"
	case modelCostReasonPartialCoverage:
		return "partial cost coverage"
	case modelCostReasonStartUnknown:
		return "task start unknown"
	case modelCostReasonEndUnknown:
		return "task end unknown"
	case modelCostReasonTakeoverUnmeasured:
		return "takeover work unmeasured"
	case modelCostReasonLeadHistoryUnmeasured:
		return "lead history unavailable"
	default:
		return "some turns unpriced"
	}
}
