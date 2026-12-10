package board

import (
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
	"github.com/avivsinai/agent-message-queue/usage/taskcost"
)

const (
	modelCostReasonPartialCoverage = "partial_coverage"
	modelCostReasonHistoryPartial  = "usage_history_incomplete"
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

type modelCostSpan struct {
	start, end time.Time
}

type modelCostEventIndex struct {
	events       map[usage.RosterKey][]taskcost.TaskEvent
	spans        map[usage.RosterKey]map[string]modelCostSpan
	participants map[string]map[usage.RosterKey]bool
	bad          map[usage.RosterKey]bool
}

func newModelCostEventIndex(messages map[string]Message) modelCostEventIndex {
	index := modelCostEventIndex{
		events:       make(map[usage.RosterKey][]taskcost.TaskEvent),
		spans:        make(map[usage.RosterKey]map[string]modelCostSpan),
		participants: make(map[string]map[usage.RosterKey]bool),
		bad:          make(map[usage.RosterKey]bool),
	}
	keys := make([]string, 0, len(messages))
	for key := range messages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	seen := map[string]bool{}
	taskEvents := map[string][]taskcost.TaskEvent{}
	for _, key := range keys {
		message := messages[key]
		if message.ID != "" && seen[message.ID] {
			continue
		}
		event, sender, present, valid := modelCostEvent(message)
		if !present {
			continue
		}
		if message.ID != "" {
			seen[message.ID] = true
		}
		seats := []usage.RosterKey{sender}
		for _, handle := range message.To {
			if handle != "" && handle != sender.Handle {
				seats = append(seats, usage.RosterKey{Session: message.Session, Handle: handle})
			}
		}
		if !valid {
			// Unreadable or conflicting work history cannot prove exclusivity.
			for _, seat := range seats {
				index.bad[seat] = true
			}
			continue
		}
		if index.participants[event.ID] == nil {
			index.participants[event.ID] = map[usage.RosterKey]bool{}
		}
		for _, seat := range seats {
			index.participants[event.ID][seat] = true
		}
		// Reviews and audits prove participation, not another open work
		// interval after the task's final explicit delivery.
		name, _ := message.Context["event"].(string)
		if event.Delivered || name != "reviewed" && name != "audited" && message.Kind != "review_response" {
			taskEvents[event.ID] = append(taskEvents[event.ID], event)
		}
	}
	for taskID, seats := range index.participants {
		events := taskEvents[taskID]
		var span modelCostSpan
		for _, event := range events {
			if span.start.IsZero() || event.At.Before(span.start) {
				span.start = event.At
			}
			if event.Delivered && span.end.Before(event.At) {
				span.end = event.At
			}
		}
		for seat := range seats {
			index.events[seat] = append(index.events[seat], events...)
			if index.spans[seat] == nil {
				index.spans[seat] = map[string]modelCostSpan{}
			}
			index.spans[seat][taskID] = span
		}
	}
	return index
}

// modelCostEvent keeps every canonical task-labelled or context-tagged record
// needed to establish seat exclusivity. Only an explicit delivered event
// closes a round. Other records include assignments and rework; a legacy kind
// alone cannot fabricate the final delivery that ends this measurement.
func modelCostEvent(m Message) (taskcost.TaskEvent, usage.RosterKey, bool, bool) {
	seat := usage.RosterKey{Session: m.Session, Handle: m.From}
	rawTask, hasContext := m.Context["task"]
	labelTask := firstTaskLabel(m.Labels)
	if !hasContext && labelTask == "" {
		return taskcost.TaskEvent{}, seat, false, false
	}
	contextTask := ""
	if hasContext && rawTask != nil {
		var ok bool
		contextTask, ok = rawTask.(string)
		if !ok {
			return taskcost.TaskEvent{}, seat, true, false
		}
	}
	id, err := modelEventTaskID(contextTask, m.Labels)
	if err != nil {
		return taskcost.TaskEvent{}, seat, true, false
	}
	at, err := time.Parse(time.RFC3339Nano, m.Created)
	if err != nil {
		return taskcost.TaskEvent{}, seat, true, false
	}
	delivered := false
	if value, present := m.Context["event"]; present && value != nil {
		name, ok := value.(string)
		if !ok {
			return taskcost.TaskEvent{}, seat, true, false
		}
		delivered = name == "delivered"
	}
	return taskcost.TaskEvent{ID: id, At: at.UTC(), Delivered: delivered}, seat, true, true
}

func (index modelCostEventIndex) exclusive(seat usage.RosterKey, span modelCostSpan) bool {
	return !index.bad[seat] && taskcost.Exclusive(index.events[seat], span.start, span.end)
}

func (h *ModelHistory) attachModelTaskCosts(s Snapshot) {
	if s.modelCostHistory == nil && !s.modelCostHistoryPartial {
		return
	}
	mapping := UsageMapping(s.nativeConversations())
	index := newModelCostEventIndex(s.Messages)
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
	accepted := map[string]bool{}
	for _, task := range SettledModelTasks(h.Tasks, h.Report.Window) {
		accepted[task.Task] = true
	}
	for i := range h.Tasks {
		task := &h.Tasks[i]
		if !accepted[task.Task] {
			continue
		}
		workerSession, workerKnown := index.session(task.Task, task.Seat)
		workerKey := usage.RosterKey{Session: workerSession, Handle: task.Seat}
		workerSpan, ok := index.spans[workerKey][task.Task]
		if !workerKnown || !ok || workerSpan.start.IsZero() || workerSpan.end.IsZero() {
			task.Cost = ModelCost{Status: taskcost.StatusUnavailable, Reason: taskcost.ReasonNotExclusive}
			continue
		}
		worker := modelCostForSeat(workerKey, workerSpan, mapping, refs, s.modelCostHistory)
		lead := taskcost.TaskCostResult{Status: taskcost.StatusUnavailable, Reason: taskcost.ReasonNoRows}
		leadExclusive := false
		if task.Lead != nil {
			leadSession, leadKnown := index.session(task.Task, *task.Lead)
			leadKey := usage.RosterKey{Session: leadSession, Handle: *task.Lead}
			switch {
			case leadKnown && leadKey == workerKey:
				// A self-led task already includes this seat in the worker cost.
				lead = taskcost.TaskCostResult{Status: taskcost.StatusOK}
				leadExclusive = true
			case leadKnown:
				lead = modelCostForSeat(leadKey, workerSpan, mapping, refs, s.modelCostHistory)
				leadExclusive = index.exclusive(leadKey, workerSpan)
			}
		}
		composed := taskcost.ComposeTaskCost(worker, lead, index.exclusive(workerKey, workerSpan), leadExclusive)
		if s.modelCostHistoryPartial {
			composed = modelTaskCostWithPartialHistory(composed)
		}
		task.Cost = ModelCost{
			Status: composed.Status, USD: composed.USD, Reason: composed.Reason,
			PricedRows: composed.PricedRows, AcceptedRows: composed.AcceptedRows,
		}
	}
}

// session uses task participants, not the current root or whichever roster
// entry happens to carry the same handle. Its bool distinguishes a unique
// base session from missing or multi-session evidence.
func (index modelCostEventIndex) session(taskID, handle string) (string, bool) {
	session, found := "", false
	for seat := range index.participants[taskID] {
		if seat.Handle != handle {
			continue
		}
		if found && session != seat.Session {
			return "", false
		}
		session, found = seat.Session, true
	}
	return session, found
}

func modelCostForSeat(seat usage.RosterKey, span modelCostSpan, mapping map[usage.SessionRef]usage.RosterKey, refs []usage.SessionRef, rows map[usage.SessionRef][]edge.HistoryLine) taskcost.TaskCostResult {
	result := taskcost.TaskCostResult{Status: taskcost.StatusUnavailable, Reason: taskcost.ReasonNoRows}
	if seat.Handle == "" || span.start.IsZero() || !span.start.Before(span.end) {
		return result
	}
	for _, ref := range refs {
		if mapping[ref] != seat {
			continue
		}
		part := taskcost.TaskCost(rows[ref], ref.ID, span.start, span.end)
		if part.AcceptedRows == 0 {
			continue
		}
		result.AcceptedRows += part.AcceptedRows
		result.PricedRows += part.PricedRows
		if part.USD != nil {
			if result.USD == nil {
				zero := 0.0
				result.USD = &zero
			}
			*result.USD += *part.USD
		}
		result.Reason = mergeModelCostReason(result.Reason, part.Reason)
	}
	if result.AcceptedRows == 0 || result.PricedRows == 0 {
		result.Status = taskcost.StatusUnavailable
		return result
	}
	if result.PricedRows == result.AcceptedRows {
		result.Status, result.Reason = taskcost.StatusOK, ""
	} else {
		result.Status, result.Reason = taskcost.StatusPartial, taskcost.ReasonUnpricedRows
	}
	return result
}

func modelTaskCostWithPartialHistory(result taskcost.TaskCostResult) taskcost.TaskCostResult {
	if result.Status == taskcost.StatusUnavailable {
		result.Reason = modelCostReasonHistoryPartial
		return result
	}
	result.Status = taskcost.StatusPartial
	result.Reason = modelCostReasonHistoryPartial
	return result
}

func mergeModelCostReason(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" || a == b {
		return a
	}
	return modelCostReasonPartialCoverage
}

func (group *modelQualityAggregate) addModelTaskCost(task ModelTask) {
	cost := &group.modelCost
	cost.AcceptedTasks++
	cost.AcceptedRows += task.Cost.AcceptedRows
	cost.PricedRows += task.Cost.PricedRows
	cost.Reason = mergeModelCostReason(cost.Reason, task.Cost.Reason)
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
	result := ModelCost{Status: taskcost.StatusUnavailable, Reason: cost.Reason,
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
	case modelCostReasonPartialCoverage:
		return "partial cost coverage"
	default:
		return "some turns unpriced"
	}
}
