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

// AttachQualityChange adds the open template change to the shared report. An
// exact report-window match is reused; any other start gets its own history
// window and a separate post-start task count.
func (s Snapshot) AttachQualityChange(report *ModelsReport, now time.Time) error {
	if report == nil {
		return nil
	}
	change, err := s.OpenQualityChange()
	if err != nil || change == nil {
		return err
	}
	until := change.Started.Add(time.Duration(change.WindowSeconds) * time.Second)
	historyReport := *report
	exact := report.Window.Since.Equal(change.Started) && report.Window.Until.Equal(until)
	if !exact {
		history, err := s.ModelHistory(change.Started, until)
		if err != nil {
			return err
		}
		historyReport = history.Report
	}
	metrics := qualityChangeWindowMetrics(historyReport, *change)
	if exact && now.Equal(until) {
		metrics.TasksSinceStart = metrics.WindowTasks
	} else {
		history, err := s.ModelHistory(change.Started, now)
		if err != nil {
			return err
		}
		metrics.TasksSinceStart = qualityChangeTaskCount(history.Report, *change)
	}
	evaluation := change.Evaluate(metrics, now)
	report.QualityChange = &evaluation
	return nil
}

func qualityChangeWindowMetrics(report ModelsReport, change QualityChange) QualityChangeMetrics {
	metrics := QualityChangeMetrics{WindowComplete: report.Window.Covered}
	for _, model := range report.Models {
		if model.Model != change.Model || (model.Size != "" && model.Size != "all") {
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

func qualityChangeTaskCount(report ModelsReport, change QualityChange) int {
	tasks := 0
	for _, model := range report.Models {
		if model.Model == change.Model && (model.Size == "" || model.Size == "all") {
			tasks += model.Tasks.Delivered - model.Tasks.AwaitingReview
		}
	}
	return tasks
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
