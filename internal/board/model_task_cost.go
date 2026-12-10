package board

import (
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
	"github.com/avivsinai/agent-message-queue/usage/taskcost"
)

const (
	modelCostReasonPartialCoverage       = "partial_coverage"
	modelCostReasonHistoryPartial        = "usage_history_incomplete"
	modelCostReasonStartUnknown          = "start_unknown"
	modelCostReasonEndUnknown            = "end_unknown"
	modelCostReasonTakeoverUnmeasured    = "takeover_unmeasured"
	modelCostReasonFinalReviewUnmeasured = "lead_final_review_unmeasured"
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
)

type modelCostEventIndex struct {
	events       map[modelCostSeatKey][]taskcost.TaskEvent
	participants map[modelCostTaskKey]map[modelCostSeatKey]bool
	bad          map[modelCostSeatKey]bool
}

func modelCostMessageRoot(message Message) string {
	if message.Root != "" {
		return message.Root
	}
	return message.Namespace
}

func newModelCostEventIndex(messages map[string]Message) modelCostEventIndex {
	index := modelCostEventIndex{
		events:       make(map[modelCostSeatKey][]taskcost.TaskEvent),
		participants: make(map[modelCostTaskKey]map[modelCostSeatKey]bool),
		bad:          make(map[modelCostSeatKey]bool),
	}
	keys := make([]string, 0, len(messages))
	for key := range messages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	seen := map[modelCostMessageKey]bool{}
	taskEvents := map[modelCostTaskKey][]taskcost.TaskEvent{}
	for _, key := range keys {
		message := messages[key]
		root := modelCostMessageRoot(message)
		messageKey := modelCostMessageKey{root: root, id: message.ID}
		if message.ID != "" && seen[messageKey] {
			continue
		}
		event, sender, kind, valid := modelCostEvent(message)
		if kind == modelCostRecordIgnored {
			continue
		}
		if message.ID != "" {
			seen[messageKey] = true
		}
		taskKey := modelCostTaskKey{root: root, id: event.ID}
		seats := []modelCostSeatKey{{root: root, seat: sender}}
		for _, handle := range message.To {
			if handle != "" && handle != sender.Handle {
				seats = append(seats, modelCostSeatKey{root: root, seat: usage.RosterKey{Session: message.Session, Handle: handle}})
			}
		}
		if !valid {
			// Unreadable or conflicting work history cannot prove exclusivity.
			for _, seat := range seats {
				index.bad[seat] = true
			}
			continue
		}
		if index.participants[taskKey] == nil {
			index.participants[taskKey] = map[modelCostSeatKey]bool{}
		}
		for _, seat := range seats {
			index.participants[taskKey][seat] = true
		}
		if kind == modelCostRecordOpens || kind == modelCostRecordDelivers {
			taskEvents[taskKey] = append(taskEvents[taskKey], event)
		}
	}
	for taskKey, seats := range index.participants {
		for seat := range seats {
			index.events[seat] = append(index.events[seat], taskEvents[taskKey]...)
		}
	}
	return index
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

// uniqueSeat is the compatibility path until ModelTask carries its delivery
// root. Multiple roots for the same handle/task fail closed instead of joining
// another session's lifecycle. New root-aware task records use seatInTask.
func (index modelCostEventIndex) uniqueSeat(taskID, handle string) (modelCostSeatKey, bool) {
	var found modelCostSeatKey
	seen := false
	for taskKey, seats := range index.participants {
		if taskKey.id != taskID {
			continue
		}
		for seat := range seats {
			if seat.seat.Handle != handle {
				continue
			}
			if seen && seat != found {
				return modelCostSeatKey{}, false
			}
			found, seen = seat, true
		}
	}
	return found, seen
}

func (index modelCostEventIndex) seatInTask(taskKey modelCostTaskKey, handle string) (modelCostSeatKey, bool) {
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
		workerSeat, workerKnown := index.uniqueSeat(task.Task, task.Seat)
		if !workerKnown {
			task.Cost = ModelCost{Status: taskcost.StatusUnavailable, Reason: taskcost.ReasonNotExclusive}
			continue
		}
		taskKey := modelCostTaskKey{root: workerSeat.root, id: task.Task}
		workerIntervals := taskcost.ExclusiveIntervals(index.events[workerSeat], task.Task)
		switch {
		case workerIntervals.StartUnknown:
			task.Cost = ModelCost{Status: taskcost.StatusUnavailable, Reason: modelCostReasonStartUnknown}
			continue
		case index.bad[workerSeat] || !workerIntervals.Valid:
			task.Cost = ModelCost{Status: taskcost.StatusUnavailable, Reason: taskcost.ReasonNotExclusive}
			continue
		}

		leadSeat, leadKnown := modelCostSeatKey{}, false
		selfLed := false
		leadIntervals := taskcost.IntervalResult{}
		if task.Lead != nil {
			leadSeat, leadKnown = index.seatInTask(taskKey, *task.Lead)
			selfLed = leadKnown && leadSeat == workerSeat
			if leadKnown && !selfLed {
				leadIntervals = taskcost.ExclusiveIntervals(index.events[leadSeat], task.Task)
			}
		}
		parts := make([]taskcost.TaskCostResult, 0, len(workerIntervals.Spans))
		for i, span := range workerIntervals.Spans {
			worker := modelCostForSeatSpan(workerSeat.seat, span, mapping, refs, s.modelCostHistory)
			lead := taskcost.TaskCostResult{Status: taskcost.StatusUnavailable, Reason: taskcost.ReasonNoRows}
			leadExclusive := false
			switch {
			case selfLed:
				lead = taskcost.TaskCostResult{Status: taskcost.StatusOK}
				leadExclusive = true
			case leadKnown:
				lead = modelCostForSeatSpan(leadSeat.seat, span, mapping, refs, s.modelCostHistory)
				leadExclusive = leadIntervals.Valid && !index.bad[leadSeat] && i < len(leadIntervals.Exclusive) && leadIntervals.Exclusive[i]
			}
			parts = append(parts, taskcost.ComposeTaskCost(worker, lead, workerIntervals.Exclusive[i], leadExclusive))
		}
		composed := combineModelCostIntervals(parts)
		if s.modelCostHistoryPartial {
			composed = modelTaskCostWithPartialHistory(composed)
		}
		task.Cost = ModelCost{
			Status: composed.Status, USD: composed.USD, Reason: composed.Reason,
			PricedRows: composed.PricedRows, AcceptedRows: composed.AcceptedRows,
		}
		if task.Cost.Status != taskcost.StatusUnavailable {
			switch {
			case task.FinalVerdict != nil && *task.FinalVerdict == "takeover":
				task.Cost.Status, task.Cost.Reason = taskcost.StatusPartial, modelCostReasonTakeoverUnmeasured
			case workerIntervals.EndUnknown:
				task.Cost.Status, task.Cost.Reason = taskcost.StatusPartial, modelCostReasonEndUnknown
			case task.Cost.Status == taskcost.StatusOK && task.FinalVerdict != nil:
				task.Cost.Status, task.Cost.Reason = taskcost.StatusPartial, modelCostReasonFinalReviewUnmeasured
			}
		} else if workerIntervals.EndUnknown && task.Cost.Reason == taskcost.ReasonNoRows {
			task.Cost.Status, task.Cost.Reason = taskcost.StatusPartial, modelCostReasonEndUnknown
		}
	}
}

func combineModelCostIntervals(parts []taskcost.TaskCostResult) taskcost.TaskCostResult {
	result := taskcost.TaskCostResult{Status: taskcost.StatusUnavailable}
	allOK := len(parts) > 0
	var total float64
	hasAmount := false
	for _, part := range parts {
		result.AcceptedRows += part.AcceptedRows
		result.PricedRows += part.PricedRows
		result.Reason = mergeModelCostReason(result.Reason, part.Reason)
		allOK = allOK && part.Status == taskcost.StatusOK
		if part.USD != nil {
			total += *part.USD
			hasAmount = true
		}
	}
	if hasAmount {
		result.USD = &total
		if allOK {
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
	result := taskcost.TaskCostResult{Status: taskcost.StatusUnavailable, Reason: taskcost.ReasonNoRows}
	if seat.Handle == "" || span.Start.IsZero() || !span.Start.Before(span.End) {
		return result
	}
	for _, ref := range refs {
		if mapping[ref] != seat {
			continue
		}
		part := taskcost.TaskCost(rows[ref], ref.ID, span.Start, span.End)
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
	case modelCostReasonStartUnknown:
		return "task start unknown"
	case modelCostReasonEndUnknown:
		return "task end unknown"
	case modelCostReasonTakeoverUnmeasured:
		return "takeover work unmeasured"
	case modelCostReasonFinalReviewUnmeasured:
		return "final lead review unmeasured"
	default:
		return "some turns unpriced"
	}
}
