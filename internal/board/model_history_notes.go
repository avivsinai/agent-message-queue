package board

import (
	"fmt"
	"sort"
	"time"
)

const modelReportWindow = 7 * 24 * time.Hour

func (s Snapshot) attachModelHistoryReport(m *Model, now time.Time) {
	s.attachModelHistoryReportCached(m, now, nil)
}

func (s Snapshot) attachModelHistoryReportCached(m *Model, now time.Time, memo *RequestMemo) {
	if !s.modelHistorySourceComplete() {
		return
	}
	since := now.Add(-modelReportWindow)
	var attribution *modelAttributionContext
	attributionKey := ""
	if memo != nil && s.Generation != 0 {
		ctx := s.newModelAttributionContext()
		attribution = &ctx
		var err error
		attributionKey, err = ctx.cacheKey()
		if err != nil {
			memo = nil
		}
	}
	report, err := memo.modelHistoryReport(s.Generation, since, now, attributionKey, func() (ModelsReport, error) {
		history, err := s.modelHistoryWithContext(since, now, attribution)
		return history.Report, err
	})
	if err == nil {
		m.Models = &report
	}
}

type modelReportCacheKey struct {
	since, until time.Time
	attribution  string
}

func cloneModelPointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

// cloneModelsReport keeps the memo's value private from every projected model.
func cloneModelsReport(report ModelsReport) ModelsReport {
	out := report
	out.Notes = append([]string(nil), report.Notes...)
	if report.Unattributed != nil {
		unattributed := *report.Unattributed
		if report.Unattributed.Reasons != nil {
			unattributed.Reasons = make(map[string]int, len(report.Unattributed.Reasons))
			for reason, count := range report.Unattributed.Reasons {
				unattributed.Reasons[reason] = count
			}
		}
		out.Unattributed = &unattributed
	}
	if report.QualityChange != nil {
		change := *report.QualityChange
		change.Baseline.Rate = cloneModelPointer(change.Baseline.Rate)
		change.Current.Rate = cloneModelPointer(change.Current.Rate)
		out.QualityChange = &change
	}
	if report.Models != nil {
		out.Models = make([]ModelQuality, len(report.Models))
		for i, quality := range report.Models {
			quality.ConfirmedN = cloneModelPointer(quality.ConfirmedN)
			quality.DeclaredUnconfirmedN = cloneModelPointer(quality.DeclaredUnconfirmedN)
			quality.Rates.FirstPass = cloneModelPointer(quality.Rates.FirstPass)
			quality.Rates.ReworkRoundsMean = cloneModelPointer(quality.Rates.ReworkRoundsMean)
			quality.Rates.Takeover = cloneModelPointer(quality.Rates.Takeover)
			quality.Rates.Escape = cloneModelPointer(quality.Rates.Escape)
			quality.Rates.FalseDone = cloneModelPointer(quality.Rates.FalseDone)
			quality.CostPerAccepted.USD = cloneModelPointer(quality.CostPerAccepted.USD)
			if quality.Tagged != nil {
				tagged := quality.Tagged
				quality.Tagged = make([]ModelMiss, len(tagged))
				for j, tag := range tagged {
					if tag.Examples != nil {
						examples := tag.Examples
						tag.Examples = make([]ModelExample, len(examples))
						for k, example := range examples {
							example.Repo = cloneModelPointer(example.Repo)
							tag.Examples[k] = example
						}
					}
					quality.Tagged[j] = tag
				}
			}
			out.Models[i] = quality
		}
	}
	return out
}

func (h *ModelHistory) completeModelReport(events []modelEvent) {
	h.Report.Models = aggregateModelQuality(*h)
	h.Report.Notes, h.Report.Unattributed = modelHistoryDiagnostics(*h, events)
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
	if len(byReason) == 0 && len(missingLineage) == 0 && history.InvalidEvents == 0 {
		return nil, nil
	}
	var notes []string
	if history.InvalidEvents > 0 {
		notes = append(notes, fmt.Sprintf("invalid_event=%d: %s", history.InvalidEvents,
			modelHistoryCount(history.InvalidEvents, "typed model event", "could not be evaluated")))
	}
	separateSeatReason := unattributed > 0 && byReason["seat_not_declared"] == unattributed
	if separateSeatReason {
		notes = append(notes, fmt.Sprintf("%d delivered %s without a declared model (seat_not_declared)", unattributed, modelHistoryPlural(unattributed, "task")))
	}
	for _, code := range sortedModelReasonCounts(byReason) {
		if code == "seat_not_declared" && separateSeatReason {
			continue
		}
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
	case "model_mismatch":
		return "native and declared models disagree"
	case "model_conflict":
		return "native model observations disagree"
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
