package board

import (
	"fmt"
	"sort"
	"time"
)

const modelReportWindow = 7 * 24 * time.Hour

func (s Snapshot) attachModelHistoryReport(m *Model, now time.Time) {
	if !s.modelHistorySourceComplete() {
		return
	}
	history, err := s.ModelHistory(now.Add(-modelReportWindow), now)
	if err == nil {
		m.Models = &history.Report
	}
}

func (h *ModelHistory) completeModelReport(events []modelEvent) {
	h.Report.Models = aggregateModelQuality(*h)
	h.Report.Notes, h.Report.Unattributed = modelHistoryDiagnostics(*h, events)
	if h.usageNote != "" {
		h.Report.Notes = append(h.Report.Notes, h.usageNote)
	}
	h.Report.UnclearOrder = modelUnclearOrder(*h)
}

func modelUnclearOrder(history ModelHistory) ModelUnclearOrder {
	unclear := ModelUnclearOrder{models: map[string]bool{}}
	for _, task := range history.Tasks {
		if task.unclear == nil || !modelTimeInWindow(task.unclear.at, history.Report.Window) {
			continue
		}
		unclear.DeliveredTasks++
		for _, model := range task.unclear.models {
			unclear.models[NormalizeModelID(model)] = true
		}
	}
	return unclear
}

func modelHistoryDiagnostics(history ModelHistory, events []modelEvent) ([]string, *ModelUnattributed) {
	byReason := map[string]int{}
	missingLineage := map[string]int{}
	findings := 0
	reviewedTasks := map[modelTaskKey]bool{}
	for _, event := range events {
		if event.kind == modelEventReviewed && modelTimeInWindow(event.at, history.Report.Window) {
			reviewedTasks[event.taskKey()] = true
		}
	}
	for _, finding := range history.Findings {
		if finding.ReviewedAt != nil && modelTimeInWindow(*finding.ReviewedAt, history.Report.Window) {
			findings++
		}
	}
	deliveredTasks, unattributed := 0, 0
	for _, task := range history.Tasks {
		if task.DeliveredAt == nil {
			if reviewedTasks[task.key] {
				missingLineage[modelHistoryTaskReason(task)]++
			}
			continue
		}
		if !modelTimeInWindow(*task.DeliveredAt, history.Report.Window) {
			continue
		}
		deliveredTasks++
		if !ModelAttributionUsable(task.Model, task.ModelStatus) {
			unattributed++
			byReason[modelHistoryTaskReason(task)]++
		}
	}
	if len(byReason) == 0 && len(missingLineage) == 0 && history.InvalidEvents == 0 && history.untaggedReviews == 0 {
		return nil, nil
	}
	var notes []string
	if unattributed > 0 {
		unit, verb := "tasks", "are"
		if unattributed == 1 {
			unit, verb = "task", "is"
		}
		notes = append(notes, fmt.Sprintf("%d %s had no known model and %s not counted", unattributed, unit, verb))
	}
	if history.untaggedReviews > 0 {
		notes = append(notes, fmt.Sprintf("untagged_review=%d: %s", history.untaggedReviews,
			modelHistoryCount(history.untaggedReviews, "review response", "missing task:<id> metadata")))
	}
	if history.InvalidEvents > 0 {
		notes = append(notes, fmt.Sprintf("invalid_event=%d: %s", history.InvalidEvents,
			modelHistoryCount(history.InvalidEvents, "typed model event", "could not be evaluated")))
	}
	for _, code := range sortedModelReasonCounts(byReason) {
		notes = append(notes, fmt.Sprintf("%s=%d: %s", code, byReason[code],
			modelHistoryCount(byReason[code], "delivered task", modelHistoryReasonText(code))))
	}
	for _, code := range sortedModelReasonCounts(missingLineage) {
		notes = append(notes, fmt.Sprintf("%s=%d: %s", code, missingLineage[code],
			modelHistoryCount(missingLineage[code], "task record", modelHistoryReasonText(code))))
	}
	if deliveredTasks > 0 {
		notes = append(notes, fmt.Sprintf("tasks=%d: %s", deliveredTasks,
			modelHistoryCount(deliveredTasks, "delivered task", "in the report window")))
	}
	if findings > 0 {
		notes = append(notes, fmt.Sprintf("findings=%d: %s", findings,
			modelHistoryCount(findings, "typed finding", "in the report window")))
	}
	if unattributed == 0 {
		return notes, nil
	}
	return notes, &ModelUnattributed{DeliveredTasks: unattributed, Reasons: byReason}
}

func modelHistoryTaskReason(task ModelTask) string {
	if task.ModelReason != "" {
		return task.ModelReason
	}
	return "model_delivery_missing"
}

func modelHistoryCount(count int, unit, text string) string {
	return fmt.Sprintf("%d %s: %s", count, modelHistoryPlural(count, unit), text)
}

func modelHistoryPlural(count int, unit string) string {
	if count == 1 {
		return unit
	}
	return unit + "s"
}

func sortedModelReasonCounts(counts map[string]int) []string {
	codes := make([]string, 0, len(counts))
	for code := range counts {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	return codes
}

func modelHistoryReasonText(code string) string {
	switch code {
	case "seat_not_declared":
		return "no team record declares this seat"
	case "model_history_missing":
		return "the team declaration does not cover this time"
	case "team_record_unavailable":
		return "team records cannot be read"
	case "team_record_unreadable":
		return "a team record cannot be read"
	case "declared_model_unavailable":
		return "the team record has no model for this seat"
	case modelReasonMixed:
		return "the seat used more than one model"
	case modelReasonNoUse:
		return "no use recorded in the task's time"
	case modelReasonNoConversation:
		return "conversation not known"
	case "review_before_delivery":
		return "no exact delivery precedes this review"
	case "original_delivery_missing":
		return "no exact delivery precedes this escape"
	case "conflicting_deliveries":
		return "exact deliveries disagree"
	case "conflicting_review_times":
		return "same-time reviews disagree"
	case "model_delivery_missing":
		return "no exact delivery identifies this worker"
	default:
		return "the worker model is unknown"
	}
}
