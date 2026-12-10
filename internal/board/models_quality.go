package board

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	ModelsTunerFindingThreshold = 30
	ModelsAuditTaskThreshold    = 20
	qualityProposalLabel        = "quality-proposal"
	qualityProposalSubject      = "Question: Apply one coder-template edit for "
)

// ModelGateResult is the deterministic scheduler decision. Model, Miss and
// Count select the first highest qualifying row for the tuner skill.
type ModelGateResult struct {
	Gate   string `json:"gate"`
	Due    bool   `json:"due"`
	Reason string `json:"reason,omitempty"`
	Model  string `json:"model,omitempty"`
	Team   string `json:"team,omitempty"`
	Miss   string `json:"miss,omitempty"`
	Count  int    `json:"count,omitempty"`
}

// AttachQualityChange adds the open template change to the shared report.
// All time bounds come from the published snapshot, not the reader's clock.
func (s Snapshot) AttachQualityChange(report *ModelsReport, now time.Time) error {
	if report == nil {
		return nil
	}
	change, err := s.OpenQualityChange()
	if err != nil || change == nil {
		return err
	}
	latest := change.Started.Add(QualityChangeMaxAge)
	if !now.After(change.Started) {
		evaluation := change.Evaluate(QualityChangeMetrics{WindowUntil: latest}, now)
		report.QualityChange = &evaluation
		return nil
	}

	observed, err := s.ModelHistory(change.Started, now)
	if err != nil {
		return err
	}
	baselineHistory, err := s.ModelHistory(change.BaselineSince, now)
	if err != nil {
		return err
	}
	exact := report.Window.Since.Equal(change.Started) && report.Window.Until.Equal(now)
	tasksSinceStart := qualityChangeDeliveryCount(observed.Tasks, ModelsWindow{Since: change.Started, Until: now}, *change)
	if exact {
		tasksSinceStart = qualityChangeReportMetrics(*report, *change).WindowTasks
	}
	until, historyUntil := latest, latest
	if cutoff := qualityChangeThirtiethDelivery(observed.Tasks, *change); cutoff != nil && cutoff.Before(latest) {
		until = *cutoff
		historyUntil = cutoff.Add(time.Nanosecond) // include the threshold delivery
	} else if now.Before(latest) {
		historyUntil = now
	}
	historyReport := observed.Report
	if exact {
		historyReport = *report
	}
	if !historyUntil.Equal(now) {
		history, err := s.ModelHistory(change.Started, historyUntil)
		if err != nil {
			return err
		}
		historyReport = history.Report
	}
	metrics := qualityChangeHistoryMetrics(observed, ModelsWindow{Since: change.Started, Until: historyUntil, Covered: historyReport.Window.Covered && observed.Report.Window.Covered}, *change)
	if exact && tasksSinceStart < QualityChangeTaskThreshold && now.Before(latest) {
		metrics = qualityChangeReportMetrics(*report, *change)
	}
	metrics.TasksSinceStart = tasksSinceStart
	metrics.WindowUntil = until
	evaluation := change.Evaluate(metrics, now)
	baselineMetrics := qualityChangeHistoryMetrics(baselineHistory, ModelsWindow{Since: change.BaselineSince, Until: change.BaselineUntil, Covered: baselineHistory.Report.Window.Covered}, *change)
	evaluation.Baseline = QualityMeasurement{
		N: baselineMetrics.WindowTasks, Since: change.BaselineSince, Until: change.BaselineUntil,
		Complete: baselineMetrics.WindowComplete,
		Verified: baselineMetrics.WindowComplete && baselineMetrics.WindowTasks > 0,
	}
	if evaluation.Baseline.Verified {
		rate := float64(baselineMetrics.WindowFindings) / float64(baselineMetrics.WindowTasks)
		evaluation.Baseline.Rate = &rate
	}
	report.QualityChange = &evaluation
	return nil
}

// qualityChangeHistoryMetrics selects only settled tasks (pass or takeover).
// aggregateModelQuality then retains every review round on those tasks.
func qualityChangeHistoryMetrics(history ModelHistory, window ModelsWindow, change QualityChange) QualityChangeMetrics {
	tasks := make([]ModelTask, 0, len(history.Tasks))
	pending := 0
	for _, task := range history.Tasks {
		if task.DeliveredAt == nil || !modelTimeInWindow(*task.DeliveredAt, window) || !sameQualityModel(task.Model, change.Model) || !ModelAttributionUsable(task.Model, task.ModelStatus) {
			continue
		}
		if task.FinalVerdict == nil || (*task.FinalVerdict != "pass" && *task.FinalVerdict != "takeover") {
			pending++
			continue
		}
		tasks = append(tasks, task)
	}
	history.Tasks = tasks
	history.Report.Window = window
	history.Report.Models = aggregateModelQuality(history)
	metrics := qualityChangeReportMetrics(history.Report, change)
	metrics.pendingReviews = pending
	return metrics
}

func qualityChangeReportMetrics(report ModelsReport, change QualityChange) QualityChangeMetrics {
	metrics := QualityChangeMetrics{WindowComplete: report.Window.Covered}
	for _, model := range report.Models {
		if !sameQualityModel(model.Model, change.Model) || (model.Size != "" && model.Size != "all") || !hasAttributedTasks(model) {
			continue
		}
		metrics.WindowTasks += model.Tasks.Delivered - model.Tasks.AwaitingReview
		for _, miss := range model.Tagged {
			if miss.Miss == change.Miss {
				metrics.WindowFindings += miss.Count
			}
		}
	}
	return metrics
}

func sameQualityModel(a, b string) bool {
	a, b = NormalizeModelID(a), NormalizeModelID(b)
	return a != "" && a == b
}

func qualityChangeDeliveryCount(tasks []ModelTask, window ModelsWindow, change QualityChange) int {
	count := 0
	for _, task := range tasks {
		if task.DeliveredAt != nil && modelTimeInWindow(*task.DeliveredAt, window) && sameQualityModel(task.Model, change.Model) && ModelAttributionUsable(task.Model, task.ModelStatus) {
			count++
		}
	}
	return count
}

func qualityChangeThirtiethDelivery(tasks []ModelTask, change QualityChange) *time.Time {
	var delivered []time.Time
	for _, task := range tasks {
		if !sameQualityModel(task.Model, change.Model) || !ModelAttributionUsable(task.Model, task.ModelStatus) || task.DeliveredAt == nil || task.DeliveredAt.Before(change.Started) {
			continue

		}
		delivered = append(delivered, *task.DeliveredAt)
	}
	if len(delivered) < QualityChangeTaskThreshold {
		return nil
	}
	slices.SortFunc(delivered, time.Time.Compare)
	return &delivered[QualityChangeTaskThreshold-1]
}

// ModelGate evaluates tuner or audit without starting either workflow.
func (s Snapshot) ModelGate(report ModelsReport, gate string, now time.Time) (ModelGateResult, error) {
	result := ModelGateResult{Gate: gate, Reason: "insufficient_findings"}
	switch gate {
	case "audit":
		result.Reason = "insufficient_tasks"
	case "tuner":
	default:
		return result, fmt.Errorf("unknown models gate %q", gate)
	}
	if !report.Window.Covered {
		result.Reason = "history_incomplete"
		return result, nil
	}
	if gate == "tuner" {
		change, err := s.OpenQualityChange()
		if err != nil {
			return result, err
		}
		if change != nil {
			result.Reason = "open_quality_change"
			return result, nil
		}
		if s.hasOpenQualityProposal() {
			result.Reason = "open_quality_proposal"
			return result, nil
		}
	} else {
		tasks := 0
		for _, model := range report.Models {
			if model.Size == "" || model.Size == "all" {
				tasks += model.Tasks.Delivered - model.Tasks.AwaitingReview
			}
		}
		if tasks >= ModelsAuditTaskThreshold {
			result.Due, result.Reason = true, ""
		}
		return result, nil
	}

	unchanged := s.recentUnchangedProposals(now)
	return GateTuner(ModelHistory{Report: report}, false, func(model, miss string) bool {
		return unchanged[qualityProposalKey{model: model, miss: miss}]
	}), nil
}

func (s Snapshot) hasOpenQualityProposal() bool {
	for key := range s.openObligations(time.Time{}) {
		m := s.Messages[key]
		if m.Kind == "question" && slices.Contains(m.Labels, qualityProposalLabel) {
			return true
		}
	}
	return false
}

type qualityProposalKey struct{ model, miss string }

func (s Snapshot) recentUnchangedProposals(now time.Time) map[qualityProposalKey]bool {
	proposals := map[string]qualityProposalKey{}
	for _, m := range s.Messages {
		if m.Kind == "question" && slices.Contains(m.Labels, qualityProposalLabel) {
			if key, ok := qualityProposalIdentity(m.Subject); ok {
				proposals[m.ID] = key
			}
		}
	}
	unchanged := map[qualityProposalKey]bool{}
	for _, m := range s.Messages {
		if m.Kind != "answer" || m.From != "user" || len(m.Refs) == 0 || strings.TrimSpace(s.messageEnvelope(m.Key).Body) != "Leave unchanged" {
			continue
		}
		key, ok := proposals[m.Refs[len(m.Refs)-1]]
		if !ok || unchanged[key] {
			continue
		}
		answered, err := time.Parse(time.RFC3339Nano, m.Created)
		if err == nil && !answered.Before(now.Add(-QualityChangeMaxAge)) && !answered.After(now) {
			unchanged[key] = true
		}
	}
	return unchanged
}

func qualityProposalIdentity(subject string) (qualityProposalKey, bool) {
	identity, ok := strings.CutPrefix(subject, qualityProposalSubject)
	if !ok {
		return qualityProposalKey{}, false
	}
	model, miss, ok := strings.Cut(identity, " ")
	if !ok || model == "" || !validQualityMiss(miss) {
		return qualityProposalKey{}, false
	}
	return qualityProposalKey{model: model, miss: miss}, true
}
